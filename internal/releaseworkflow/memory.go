// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package releaseworkflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/autobrr/upbrr/pkg/api"
)

type creationReceipt struct {
	fingerprint api.WorkflowFingerprint
	workflowID  api.WorkflowID
}

// MemoryRepository is a concurrency-safe owner-scoped workflow repository.
type MemoryRepository struct {
	mu            sync.RWMutex
	states        map[api.WorkflowID]*memoryState
	creationKeys  map[string]creationReceipt
	operations    map[api.WorkflowOperationID]api.ReleaseWorkflowOperationRecord
	intents       map[string]api.ReleaseWorkflowIntentRecord
	continuations map[api.WorkflowID]api.ReleaseWorkflowContinuationRecord
	events        map[api.WorkflowID][]api.WorkflowEvent
	eventKeys     map[api.WorkflowID]map[string]api.WorkflowEvent
	effects       map[string]api.ReleaseWorkflowEffectRecord
	work          map[string]api.ReleaseWorkflowWorkRecord
}

// memoryState caches an already JSON-normalized State after Create/Save so Load
// can deep-copy it directly without repeated JSON marshaling/unmarshaling.
// Cached State must not be mutated; writers replace entries. Checkpoint-only
// entries retain their existing JSON cloning behavior until Save.
type memoryState struct {
	State
	cacheJSON bool
}

func (s *memoryState) clone() (State, error) {
	if !s.cacheJSON {
		return cloneState(s.State)
	}
	if cloned, ok := cloneNormalizedState(s.State); ok {
		return cloned, nil
	}
	return cloneState(s.State)
}

var (
	timeType           = reflect.TypeFor[time.Time]()
	cloneTypeInfoCache sync.Map // map[reflect.Type]*cloneTypeInfo
)

type cloneTypeInfo struct {
	hasRef    bool
	fallback  bool
	refFields []int
}

func getCloneTypeInfo(t reflect.Type) *cloneTypeInfo {
	if cached, ok := cloneTypeInfoCache.Load(t); ok {
		if info, valid := cached.(*cloneTypeInfo); valid {
			return info
		}
	}
	info := computeCloneTypeInfo(t)
	actual, _ := cloneTypeInfoCache.LoadOrStore(t, info)
	if stored, valid := actual.(*cloneTypeInfo); valid {
		return stored
	}
	return info
}

func computeCloneTypeInfo(t reflect.Type) *cloneTypeInfo {
	if cached, ok := cloneTypeInfoCache.Load(t); ok {
		if info, valid := cached.(*cloneTypeInfo); valid {
			return info
		}
	}
	info := &cloneTypeInfo{}
	if t == timeType {
		return info
	}
	switch t.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128, reflect.String:
		return info
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		info.hasRef = true
		return info
	case reflect.Array:
		elem := computeCloneTypeInfo(t.Elem())
		info.hasRef = elem.hasRef
		info.fallback = elem.fallback
		return info
	case reflect.Struct:
		for i := range t.NumField() {
			field := t.Field(i)
			fInfo := computeCloneTypeInfo(field.Type)
			if !field.IsExported() {
				if fInfo.hasRef || fInfo.fallback {
					info.fallback = true
				}
				continue
			}
			if fInfo.fallback {
				info.fallback = true
			}
			if fInfo.hasRef {
				info.hasRef = true
				info.refFields = append(info.refFields, i)
			}
		}
		return info
	case reflect.Invalid, reflect.Chan, reflect.Func, reflect.UnsafePointer:
		info.fallback = true
		return info
	default:
		info.fallback = true
		return info
	}
}

func cloneNormalizedState(state State) (State, bool) {
	// State itself has unexported transient fields (descriptionReuse, effectResolution)
	// that are always nil after Create/Save JSON normalization; clone exported fields directly.
	dst := state
	dst.descriptionReuse = nil
	dst.effectResolution = nil
	srcVal := reflect.ValueOf(&state).Elem()
	dstVal := reflect.ValueOf(&dst).Elem()
	for i := range srcVal.NumField() {
		field := srcVal.Type().Field(i)
		if !field.IsExported() {
			continue
		}
		fInfo := getCloneTypeInfo(field.Type)
		if fInfo.fallback {
			return State{}, false
		}
		if !fInfo.hasRef {
			continue
		}
		cloned, ok := deepCloneReflect(srcVal.Field(i))
		if !ok {
			return State{}, false
		}
		dstVal.Field(i).Set(cloned)
	}
	return dst, true
}

func deepCloneReflect(v reflect.Value) (reflect.Value, bool) {
	t := v.Type()
	info := getCloneTypeInfo(t)
	if info.fallback {
		return reflect.Value{}, false
	}
	if !info.hasRef {
		return v, true
	}
	//nolint:exhaustive // Type classification already handled scalar and unsupported kinds.
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return v, true
		}
		clonedElem, ok := deepCloneReflect(v.Elem())
		if !ok {
			return reflect.Value{}, false
		}
		ptr := reflect.New(t.Elem())
		ptr.Elem().Set(clonedElem)
		return ptr, true
	case reflect.Slice:
		if v.IsNil() {
			return v, true
		}
		n := v.Len()
		out := reflect.MakeSlice(t, n, n)
		elemInfo := getCloneTypeInfo(t.Elem())
		if elemInfo.fallback {
			return reflect.Value{}, false
		}
		if !elemInfo.hasRef {
			reflect.Copy(out, v)
			return out, true
		}
		for i := range n {
			elem, ok := deepCloneReflect(v.Index(i))
			if !ok {
				return reflect.Value{}, false
			}
			out.Index(i).Set(elem)
		}
		return out, true
	case reflect.Map:
		if v.IsNil() {
			return v, true
		}
		out := reflect.MakeMapWithSize(t, v.Len())
		keyInfo := getCloneTypeInfo(t.Key())
		valInfo := getCloneTypeInfo(t.Elem())
		if keyInfo.fallback || valInfo.fallback {
			return reflect.Value{}, false
		}
		iter := v.MapRange()
		for iter.Next() {
			k := iter.Key()
			if keyInfo.hasRef {
				var ok bool
				if k, ok = deepCloneReflect(k); !ok {
					return reflect.Value{}, false
				}
			}
			val := iter.Value()
			if valInfo.hasRef {
				var ok bool
				if val, ok = deepCloneReflect(val); !ok {
					return reflect.Value{}, false
				}
			}
			out.SetMapIndex(k, val)
		}
		return out, true
	case reflect.Interface:
		if v.IsNil() {
			return v, true
		}
		clonedElem, ok := deepCloneReflect(v.Elem())
		if !ok {
			return reflect.Value{}, false
		}
		out := reflect.New(t).Elem()
		out.Set(clonedElem)
		return out, true
	case reflect.Array:
		out := reflect.New(t).Elem()
		for i := range v.Len() {
			elem, ok := deepCloneReflect(v.Index(i))
			if !ok {
				return reflect.Value{}, false
			}
			out.Index(i).Set(elem)
		}
		return out, true
	case reflect.Struct:
		out := reflect.New(t).Elem()
		out.Set(v)
		for _, idx := range info.refFields {
			elem, ok := deepCloneReflect(v.Field(idx))
			if !ok {
				return reflect.Value{}, false
			}
			out.Field(idx).Set(elem)
		}
		return out, true
	default:
		return reflect.Value{}, false
	}
}

// NewMemoryRepository returns an empty in-memory workflow repository.
func NewMemoryRepository() *MemoryRepository {
	return &MemoryRepository{
		states:        make(map[api.WorkflowID]*memoryState),
		creationKeys:  make(map[string]creationReceipt),
		operations:    make(map[api.WorkflowOperationID]api.ReleaseWorkflowOperationRecord),
		intents:       make(map[string]api.ReleaseWorkflowIntentRecord),
		continuations: make(map[api.WorkflowID]api.ReleaseWorkflowContinuationRecord),
		events:        make(map[api.WorkflowID][]api.WorkflowEvent),
		eventKeys:     make(map[api.WorkflowID]map[string]api.WorkflowEvent),
		effects:       make(map[string]api.ReleaseWorkflowEffectRecord),
		work:          make(map[string]api.ReleaseWorkflowWorkRecord),
	}
}

// Create atomically creates state or returns the prior result for a matching idempotency key.
func (r *MemoryRepository) Create(
	ctx context.Context,
	ownerID string,
	idempotencyKey string,
	fingerprint api.WorkflowFingerprint,
	state State,
) (State, bool, error) {
	if err := ctx.Err(); err != nil {
		return State{}, false, fmt.Errorf("create workflow: %w", err)
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" || state.Workflow.ID == "" {
		return State{}, false, errors.New("create workflow: owner and workflow id are required")
	}
	cloned, err := cloneState(state)
	if err != nil {
		return State{}, false, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	key := ownerID + "\x00" + strings.TrimSpace(idempotencyKey)
	if strings.TrimSpace(idempotencyKey) != "" {
		if prior, ok := r.creationKeys[key]; ok {
			if prior.fingerprint != fingerprint {
				return State{}, false, ErrIdempotencyConflict
			}
			priorState, ok := r.states[prior.workflowID]
			if !ok || priorState.OwnerID != ownerID {
				return State{}, false, ErrWorkflowNotFound
			}
			result, cloneErr := priorState.clone()
			return result, true, cloneErr
		}
	}
	if _, exists := r.states[state.Workflow.ID]; exists {
		return State{}, false, ErrRevisionConflict
	}
	cloned.OwnerID = ownerID
	r.states[state.Workflow.ID] = &memoryState{State: cloned, cacheJSON: true}
	if strings.TrimSpace(idempotencyKey) != "" {
		r.creationKeys[key] = creationReceipt{fingerprint: fingerprint, workflowID: state.Workflow.ID}
	}
	result, err := r.states[state.Workflow.ID].clone()
	return result, false, err
}

// Load returns one detached owner-scoped workflow state.
func (r *MemoryRepository) Load(ctx context.Context, ownerID string, workflowID api.WorkflowID) (State, error) {
	if err := ctx.Err(); err != nil {
		return State{}, fmt.Errorf("load workflow: %w", err)
	}
	r.mu.RLock()
	state, ok := r.states[workflowID]
	r.mu.RUnlock()
	if !ok || state.OwnerID != strings.TrimSpace(ownerID) {
		return State{}, ErrWorkflowNotFound
	}
	return state.clone()
}

// Save applies one optimistic state update.
func (r *MemoryRepository) Save(ctx context.Context, ownerID string, expected api.WorkflowRevision, state State) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("save workflow: %w", err)
	}
	cloned, err := cloneState(state)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	current, ok := r.states[state.Workflow.ID]
	if !ok || current.OwnerID != strings.TrimSpace(ownerID) {
		return ErrWorkflowNotFound
	}
	if current.Workflow.Revision != expected {
		return ErrRevisionConflict
	}
	if cloned.Workflow.Revision != expected+1 {
		return errors.New("release workflow: revision must advance by one")
	}
	if resolution := state.effectResolution; resolution != nil {
		if err := r.resolveEffectUnknownLocked(
			ownerID,
			state.Workflow.ID,
			resolution.Kind,
			resolution.ScopeID,
			state.Workflow.UpdatedAt,
			resolution.Expected...); err != nil {
			return err
		}
	}
	cloned.OwnerID = current.OwnerID
	r.states[state.Workflow.ID] = &memoryState{State: cloned, cacheJSON: true}
	return nil
}

// Delete removes one owner-scoped workflow and its creation receipts.
func (r *MemoryRepository) Delete(ctx context.Context, ownerID string, workflowID api.WorkflowID) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("delete workflow: %w", err)
	}
	ownerID = strings.TrimSpace(ownerID)
	r.mu.Lock()
	defer r.mu.Unlock()
	state, ok := r.states[workflowID]
	if !ok || state.OwnerID != ownerID {
		return ErrWorkflowNotFound
	}
	delete(r.states, workflowID)
	for key, receipt := range r.creationKeys {
		if receipt.workflowID == workflowID {
			delete(r.creationKeys, key)
		}
	}
	for operationID, operation := range r.operations {
		if operation.WorkflowID == workflowID && operation.OwnerID == ownerID {
			delete(r.operations, operationID)
		}
	}
	delete(r.continuations, workflowID)
	delete(r.events, workflowID)
	delete(r.eventKeys, workflowID)
	for key, intent := range r.intents {
		if intent.OwnerID == ownerID && intent.WorkflowID == workflowID {
			delete(r.intents, key)
		}
	}
	for key, effect := range r.effects {
		if effect.OwnerID == ownerID && effect.WorkflowID == workflowID {
			delete(r.effects, key)
		}
	}
	for key, work := range r.work {
		if work.OwnerID == ownerID && work.WorkflowID == workflowID {
			delete(r.work, key)
		}
	}
	return nil
}

// CreateOperation stores a detached operation or returns a matching command receipt
// with replay=true. Conflicting command fingerprints, active work, or reused operation IDs
// return ErrOperationConflict.
func (r *MemoryRepository) CreateOperation(
	ctx context.Context,
	record api.ReleaseWorkflowOperationRecord,
) (api.ReleaseWorkflowOperationRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return api.ReleaseWorkflowOperationRecord{}, false, fmt.Errorf("create workflow operation: %w", err)
	}
	if err := record.Status.Validate(); err != nil {
		return api.ReleaseWorkflowOperationRecord{}, false, fmt.Errorf("create workflow operation: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, prior := range r.operations {
		if prior.OwnerID != record.OwnerID || prior.WorkflowID != record.WorkflowID {
			continue
		}
		if record.IdempotencyKey != "" && prior.IdempotencyKey == record.IdempotencyKey && prior.Status.Command == record.Status.Command {
			if prior.CommandFingerprint != record.CommandFingerprint {
				return api.ReleaseWorkflowOperationRecord{}, false, ErrOperationConflict
			}
			return cloneMemoryOperationRecord(prior), true, nil
		}
		if workflowOperationActive(prior.Status.Status) {
			return api.ReleaseWorkflowOperationRecord{}, false, ErrOperationConflict
		}
	}
	if _, exists := r.operations[record.OperationID]; exists {
		return api.ReleaseWorkflowOperationRecord{}, false, ErrOperationConflict
	}
	r.operations[record.OperationID] = cloneMemoryOperationRecord(record)
	return cloneMemoryOperationRecord(record), false, nil
}

// LoadOperation returns a detached operation scoped to its owner and workflow.
// Missing operations and mismatched ownership both return ErrWorkflowNotFound.
func (r *MemoryRepository) LoadOperation(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
) (api.ReleaseWorkflowOperationRecord, error) {
	if err := ctx.Err(); err != nil {
		return api.ReleaseWorkflowOperationRecord{}, fmt.Errorf("load workflow operation: %w", err)
	}
	r.mu.RLock()
	record, ok := r.operations[operationID]
	r.mu.RUnlock()
	if !ok || record.OwnerID != strings.TrimSpace(ownerID) || record.WorkflowID != workflowID {
		return api.ReleaseWorkflowOperationRecord{}, ErrWorkflowNotFound
	}
	return cloneMemoryOperationRecord(record), nil
}

// LoadOperationByIdempotency returns one exact in-memory command receipt.
func (r *MemoryRepository) LoadOperationByIdempotency(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	commandName string,
	idempotencyKey string,
) (api.ReleaseWorkflowOperationRecord, error) {
	if err := ctx.Err(); err != nil {
		return api.ReleaseWorkflowOperationRecord{}, fmt.Errorf("load workflow operation by idempotency: %w", err)
	}
	ownerID = strings.TrimSpace(ownerID)
	commandName = strings.TrimSpace(commandName)
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, record := range r.operations {
		if record.OwnerID == ownerID && record.WorkflowID == workflowID && record.Status.Command == commandName &&
			record.IdempotencyKey == idempotencyKey {
			return cloneMemoryOperationRecord(record), nil
		}
	}
	return api.ReleaseWorkflowOperationRecord{}, ErrWorkflowNotFound
}

// LoadLatestOperation returns a detached operation with the latest UpdatedAt for
// this owner and workflow, or ErrWorkflowNotFound when none exists.
func (r *MemoryRepository) LoadLatestOperation(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
) (api.ReleaseWorkflowOperationRecord, error) {
	if err := ctx.Err(); err != nil {
		return api.ReleaseWorkflowOperationRecord{}, fmt.Errorf("load latest workflow operation: %w", err)
	}
	ownerID = strings.TrimSpace(ownerID)
	r.mu.RLock()
	defer r.mu.RUnlock()
	var latest api.ReleaseWorkflowOperationRecord
	found := false
	for _, record := range r.operations {
		if record.OwnerID != ownerID || record.WorkflowID != workflowID {
			continue
		}
		if !found || record.Status.UpdatedAt.After(latest.Status.UpdatedAt) {
			latest = record
			found = true
		}
	}
	if !found {
		return api.ReleaseWorkflowOperationRecord{}, ErrWorkflowNotFound
	}
	return cloneMemoryOperationRecord(latest), nil
}

// SaveOperation replaces an owned operation only when its stored sequence matches
// expectedSequence and the replacement advances it by exactly one. Sequence conflicts
// return ErrRevisionConflict; missing or foreign records return ErrWorkflowNotFound.
func (r *MemoryRepository) SaveOperation(
	ctx context.Context,
	expectedSequence uint64,
	record api.ReleaseWorkflowOperationRecord,
) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("save workflow operation: %w", err)
	}
	if err := record.Status.Validate(); err != nil {
		return fmt.Errorf("save workflow operation: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	current, ok := r.operations[record.OperationID]
	if !ok || current.OwnerID != record.OwnerID || current.WorkflowID != record.WorkflowID {
		return ErrWorkflowNotFound
	}
	if current.Status.Sequence != expectedSequence || record.Status.Sequence != expectedSequence+1 {
		return ErrRevisionConflict
	}
	r.operations[record.OperationID] = cloneMemoryOperationRecord(record)
	return nil
}

// ListActiveOperations returns detached queued or running operations across all owners.
// The result has no guaranteed ordering and is intended for process-level recovery.
func (r *MemoryRepository) ListActiveOperations(ctx context.Context) ([]api.ReleaseWorkflowOperationRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("list active workflow operations: %w", err)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	records := make([]api.ReleaseWorkflowOperationRecord, 0)
	for _, record := range r.operations {
		if workflowOperationActive(record.Status.Status) {
			records = append(records, cloneMemoryOperationRecord(record))
		}
	}
	return records, nil
}

// ListInterruptedOperationsWithIncompleteWork finds interrupted operations whose work still needs completion.
func (r *MemoryRepository) ListInterruptedOperationsWithIncompleteWork(
	ctx context.Context, ownerID string, workflowID api.WorkflowID,
) ([]api.ReleaseWorkflowOperationRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("list interrupted workflow work: %w", err)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var records []api.ReleaseWorkflowOperationRecord
	for _, record := range r.operations {
		if record.OwnerID != ownerID || record.WorkflowID != workflowID || record.Status.Status != api.StageStatusInterrupted {
			continue
		}
		work, ok := r.work[memoryWorkKey(ownerID, workflowID, record.OperationID)]
		if ok && work.CompletedAt == nil {
			records = append(records, cloneMemoryOperationRecord(record))
		}
	}
	return records, nil
}

// AcceptIntent retains one exact desired-state request in memory.
func (r *MemoryRepository) AcceptIntent(
	ctx context.Context,
	record api.ReleaseWorkflowIntentRecord,
) (api.ReleaseWorkflowIntentRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return api.ReleaseWorkflowIntentRecord{}, false, fmt.Errorf("accept workflow intent: %w", err)
	}
	key := memoryIntentKey(record.OwnerID, record.WorkflowID, record.IdempotencyKey)
	r.mu.Lock()
	defer r.mu.Unlock()
	if prior, ok := r.intents[key]; ok {
		if prior.RequestFingerprint != record.RequestFingerprint {
			return api.ReleaseWorkflowIntentRecord{}, false, ErrIdempotencyConflict
		}
		prior.IntentPayload = append([]byte(nil), prior.IntentPayload...)
		return prior, true, nil
	}
	record.IntentPayload = append([]byte(nil), record.IntentPayload...)
	r.intents[key] = record
	return record, false, nil
}

// SaveContinuation materializes one in-memory continuation projection.
func (r *MemoryRepository) SaveContinuation(ctx context.Context, record api.ReleaseWorkflowContinuationRecord) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("save workflow continuation: %w", err)
	}
	record.Payload = append([]byte(nil), record.Payload...)
	r.mu.Lock()
	defer r.mu.Unlock()
	prior, ok := r.continuations[record.WorkflowID]
	if ok && prior.OwnerID == record.OwnerID && prior.Revision > record.Revision {
		return nil
	}
	r.continuations[record.WorkflowID] = record
	return nil
}

// AppendEvents assigns workflow-global event cursors and retains immutable copies.
func (r *MemoryRepository) AppendEvents(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	events []api.WorkflowEvent,
) ([]api.WorkflowEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("append workflow events: %w", err)
	}
	ownerID = strings.TrimSpace(ownerID)
	r.mu.Lock()
	defer r.mu.Unlock()
	state, ok := r.states[workflowID]
	if !ok || state.OwnerID != ownerID {
		return nil, ErrWorkflowNotFound
	}
	retained := r.events[workflowID]
	keys := r.eventKeys[workflowID]
	if keys == nil {
		keys = make(map[string]api.WorkflowEvent)
	}
	appended := make([]api.WorkflowEvent, 0, len(events))
	for _, event := range events {
		eventKey := fmt.Sprintf("%s:%d", event.OperationID, event.Sequence)
		if prior, ok := keys[eventKey]; ok {
			appended = append(appended, prior)
			continue
		}
		event.Sequence = uint64(len(retained) + 1)
		retained = append(retained, event)
		keys[eventKey] = event
		appended = append(appended, event)
	}
	r.events[workflowID] = retained
	r.eventKeys[workflowID] = keys
	return appended, nil
}

// LoadEvents returns retained events after one workflow cursor.
func (r *MemoryRepository) LoadEvents(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	after uint64,
	limit int,
) ([]api.WorkflowEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("load workflow events: %w", err)
	}
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	state, ok := r.states[workflowID]
	if !ok || state.OwnerID != strings.TrimSpace(ownerID) {
		return nil, ErrWorkflowNotFound
	}
	result := make([]api.WorkflowEvent, 0, min(limit, len(r.events[workflowID])))
	for _, event := range r.events[workflowID] {
		if event.Sequence <= after {
			continue
		}
		result = append(result, event)
		if len(result) == limit {
			break
		}
	}
	return result, nil
}

// BeginEffect fences one in-memory external attempt. An unknown-outcome error
// returns the blocking local record for reconciliation, without admitting an attempt.
func (r *MemoryRepository) BeginEffect(
	ctx context.Context,
	record api.ReleaseWorkflowEffectRecord,
) (api.ReleaseWorkflowEffectRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return api.ReleaseWorkflowEffectRecord{}, false, fmt.Errorf("begin workflow effect: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	latest, found := r.latestEffect(record.OwnerID, record.WorkflowID, record.Kind, record.ScopeID, record.SemanticFingerprint)
	if found {
		switch latest.Status {
		case api.WorkflowEffectStatusStarted, api.WorkflowEffectStatusUnknown:
			return latest, false, api.ErrReleaseWorkflowEffectOutcomeUnknown
		case api.WorkflowEffectStatusSucceeded:
			if latest.SemanticFingerprint != record.SemanticFingerprint {
				break
			}
			return latest, true, nil
		case api.WorkflowEffectStatusFailed:
		}
	}
	record.Status = api.WorkflowEffectStatusStarted
	r.effects[memoryEffectKey(record.OwnerID, record.WorkflowID, record.EffectID)] = record
	return record, false, nil
}

// LoadLatestEffect uses the same receipt precedence as admission, without changing authority.
func (r *MemoryRepository) LoadLatestEffect(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	kind api.WorkflowExternalEffectKind,
	scopeID string,
	fingerprint api.WorkflowFingerprint,
) (api.ReleaseWorkflowEffectRecord, error) {
	if err := ctx.Err(); err != nil {
		return api.ReleaseWorkflowEffectRecord{}, fmt.Errorf("load workflow effect: %w", err)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	record, found := r.latestEffect(ownerID, workflowID, string(kind), scopeID, fingerprint)
	if !found {
		return api.ReleaseWorkflowEffectRecord{}, ErrWorkflowNotFound
	}
	return record, nil
}

func (r *MemoryRepository) latestEffect(
	ownerID string,
	workflowID api.WorkflowID,
	kind, scopeID string,
	fingerprint api.WorkflowFingerprint,
) (api.ReleaseWorkflowEffectRecord, bool) {
	var latest api.ReleaseWorkflowEffectRecord
	found := false
	preferExact := kind == string(api.WorkflowExternalEffectClientInjection) && strings.HasPrefix(scopeID, "dry-run:")
	for _, prior := range r.effects {
		if prior.OwnerID != ownerID || prior.WorkflowID != workflowID || prior.Kind != kind ||
			prior.ScopeID != scopeID {
			continue
		}
		if !found || workflowEffectTakesPrecedence(prior, latest, fingerprint, preferExact) {
			latest = prior
			found = true
		}
	}
	if latest.CompletedAt != nil {
		latest.CompletedAt = new(*latest.CompletedAt)
	}
	return latest, found
}

// Unresolved receipts always fence the scope. For dry-run injection, an exact
// success also outranks newer terminal receipts; other effects only break ties.
func workflowEffectTakesPrecedence(candidate, other api.ReleaseWorkflowEffectRecord, fingerprint api.WorkflowFingerprint, preferExact bool) bool {
	candidateUnresolved := candidate.Status == api.WorkflowEffectStatusStarted || candidate.Status == api.WorkflowEffectStatusUnknown
	otherUnresolved := other.Status == api.WorkflowEffectStatusStarted || other.Status == api.WorkflowEffectStatusUnknown
	if candidateUnresolved != otherUnresolved {
		return candidateUnresolved
	}
	sameTime := candidate.StartedAt.Equal(other.StartedAt)
	if fingerprint != "" && (preferExact || sameTime) {
		candidateMatches := candidate.Status == api.WorkflowEffectStatusSucceeded && candidate.SemanticFingerprint == fingerprint
		otherMatches := other.Status == api.WorkflowEffectStatusSucceeded && other.SemanticFingerprint == fingerprint
		if candidateMatches != otherMatches {
			return candidateMatches
		}
	}
	if !sameTime {
		return candidate.StartedAt.After(other.StartedAt)
	}
	return candidate.EffectID > other.EffectID
}

// CompleteEffect retains one known terminal in-memory receipt. Unknown legacy
// effects may be confirmed successful, but cannot be completed as failed.
func (r *MemoryRepository) CompleteEffect(
	ctx context.Context,
	status api.WorkflowEffectStatus,
	record api.ReleaseWorkflowEffectRecord,
) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("complete workflow effect: %w", err)
	}
	key := memoryEffectKey(record.OwnerID, record.WorkflowID, record.EffectID)
	r.mu.Lock()
	defer r.mu.Unlock()
	current, ok := r.effects[key]
	confirmedLegacy := current.Status == api.WorkflowEffectStatusUnknown && status == api.WorkflowEffectStatusSucceeded && current.Submission == nil
	if !ok || current.OperationID != record.OperationID || (current.Status != api.WorkflowEffectStatusStarted && !confirmedLegacy) {
		return api.ErrReleaseWorkflowEffectConflict
	}
	current.Status = status
	current.UpdatedAt = record.UpdatedAt
	current.CompletedAt = record.CompletedAt
	r.effects[key] = current
	return nil
}

// MarkOperationEffectsUnknown fences in-memory attempts interrupted by restart.
func (r *MemoryRepository) MarkOperationEffectsUnknown(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
	now time.Time,
) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("mark workflow effects unknown: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.markOperationEffectsUnknown(ownerID, workflowID, operationID, now)
	return nil
}

// markOperationEffectsUnknown requires r.mu to be held.
func (r *MemoryRepository) markOperationEffectsUnknown(
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
	now time.Time,
) {
	for key, effect := range r.effects {
		if effect.OwnerID == ownerID && effect.WorkflowID == workflowID && effect.OperationID == operationID &&
			effect.Status == api.WorkflowEffectStatusStarted {
			effect.Status = api.WorkflowEffectStatusUnknown
			effect.UpdatedAt = now
			completed := now
			effect.CompletedAt = &completed
			r.effects[key] = effect
		}
	}
}

// RecoverLegacyEffects marks started in-memory effects unknown and returns the
// exact owner-scoped effects that require reconciliation.
func (r *MemoryRepository) RecoverLegacyEffects(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	now time.Time,
) ([]api.ReleaseWorkflowEffectRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("recover legacy workflow effects: %w", err)
	}
	if strings.TrimSpace(ownerID) == "" || workflowID == "" || now.IsZero() {
		return nil, api.ErrReleaseWorkflowEffectConflict
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	effects := make([]api.ReleaseWorkflowEffectRecord, 0)
	for key, effect := range r.effects {
		if effect.OwnerID != ownerID || effect.WorkflowID != workflowID ||
			(effect.Status != api.WorkflowEffectStatusStarted && effect.Status != api.WorkflowEffectStatusUnknown) {
			continue
		}
		if effect.Status == api.WorkflowEffectStatusStarted {
			effect.Status = api.WorkflowEffectStatusUnknown
			effect.UpdatedAt = now
			completed := now
			effect.CompletedAt = &completed
			r.effects[key] = effect
		}
		effects = append(effects, effect)
	}
	slices.SortFunc(effects, func(left, right api.ReleaseWorkflowEffectRecord) int {
		if left.StartedAt.Equal(right.StartedAt) {
			return strings.Compare(left.EffectID, right.EffectID)
		}
		if left.StartedAt.Before(right.StartedAt) {
			return -1
		}
		return 1
	})
	return effects, nil
}

// ListLegacyRecoveryWorkflowIDs returns sorted, distinct workflow IDs for this
// owner's started or unknown effects. This in-memory implementation does not require
// migration metadata; an empty owner returns api.ErrReleaseWorkflowStateNotFound.
func (r *MemoryRepository) ListLegacyRecoveryWorkflowIDs(ctx context.Context, ownerID string) ([]api.WorkflowID, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("list legacy recovery workflows: %w", err)
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return nil, api.ErrReleaseWorkflowStateNotFound
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	workflowIDs := make(map[api.WorkflowID]struct{})
	for _, effect := range r.effects {
		if effect.OwnerID == ownerID && (effect.Status == api.WorkflowEffectStatusStarted || effect.Status == api.WorkflowEffectStatusUnknown) {
			workflowIDs[effect.WorkflowID] = struct{}{}
		}
	}
	result := make([]api.WorkflowID, 0, len(workflowIDs))
	for workflowID := range workflowIDs {
		result = append(result, workflowID)
	}
	slices.Sort(result)
	return result, nil
}

// ResolveEffectUnknown records manual verification for one uncertain in-memory effect.
func (r *MemoryRepository) ResolveEffectUnknown(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	kind api.WorkflowExternalEffectKind,
	scopeID string,
	now time.Time,
	expected ...api.WorkflowExternalEffectReceipt,
) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("resolve workflow effect unknown: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.resolveEffectUnknownLocked(ownerID, workflowID, kind, scopeID, now, expected...)
}

func (r *MemoryRepository) resolveEffectUnknownLocked(
	ownerID string, workflowID api.WorkflowID, kind api.WorkflowExternalEffectKind, scopeID string, now time.Time,
	expected ...api.WorkflowExternalEffectReceipt,
) error {
	ownerID = strings.TrimSpace(ownerID)
	scopeID = strings.TrimSpace(scopeID)
	if ownerID == "" || workflowID == "" || kind == "" || scopeID == "" || now.IsZero() {
		return api.ErrReleaseWorkflowEffectConflict
	}
	latest, found := r.latestEffect(ownerID, workflowID, string(kind), scopeID, "")
	if !found {
		return api.ErrReleaseWorkflowEffectConflict
	}
	if (kind == api.WorkflowExternalEffectTrackerSubmission && len(expected) != 1) || len(expected) > 1 || (len(expected) == 1 &&
		(expected[0].EffectID != latest.EffectID || expected[0].OperationID != latest.OperationID)) {
		return api.ErrReleaseWorkflowEffectConflict
	}
	if state, ok := r.states[workflowID]; ok && state.OwnerID == ownerID {
		for _, result := range state.UploadResults {
			if result.ConfirmsSubmission(latest) {
				return api.ErrReleaseWorkflowEffectConflict
			}
		}
	}
	switch latest.Status {
	case api.WorkflowEffectStatusFailed:
		return nil
	case api.WorkflowEffectStatusUnknown:
		completed := now
		latest.Status = api.WorkflowEffectStatusFailed
		latest.UpdatedAt = now
		latest.CompletedAt = &completed
		r.effects[memoryEffectKey(ownerID, workflowID, latest.EffectID)] = latest
		return nil
	case api.WorkflowEffectStatusStarted, api.WorkflowEffectStatusSucceeded:
		return api.ErrReleaseWorkflowEffectConflict
	}
	return api.ErrReleaseWorkflowEffectConflict
}

// LoadWork returns one detached in-memory operation lease and checkpoint.
func (r *MemoryRepository) LoadWork(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
) (api.ReleaseWorkflowWorkRecord, error) {
	if err := ctx.Err(); err != nil {
		return api.ReleaseWorkflowWorkRecord{}, fmt.Errorf("load workflow work: %w", err)
	}
	key := memoryWorkKey(ownerID, workflowID, operationID)
	r.mu.RLock()
	defer r.mu.RUnlock()
	record, ok := r.work[key]
	if !ok {
		return api.ReleaseWorkflowWorkRecord{}, ErrWorkflowNotFound
	}
	record.Checkpoint = append([]byte(nil), record.Checkpoint...)
	if record.CompletedAt != nil {
		completed := *record.CompletedAt
		record.CompletedAt = &completed
	}
	return record, nil
}

// ClaimWork acquires one in-memory operation lease.
func (r *MemoryRepository) ClaimWork(ctx context.Context, record api.ReleaseWorkflowWorkRecord) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("claim workflow work: %w", err)
	}
	key := memoryWorkKey(record.OwnerID, record.WorkflowID, record.OperationID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if prior, ok := r.work[key]; ok {
		if prior.CompletedAt != nil ||
			(prior.LeaseOwner != record.LeaseOwner && prior.LeaseExpiresAt.After(record.UpdatedAt)) {
			return ErrOperationConflict
		}
	}
	record.Checkpoint = append([]byte(nil), record.Checkpoint...)
	r.work[key] = record
	return nil
}

// RenewWork extends one currently owned in-memory operation lease.
func (r *MemoryRepository) RenewWork(ctx context.Context, record api.ReleaseWorkflowWorkRecord) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("renew workflow work: %w", err)
	}
	key := memoryWorkKey(record.OwnerID, record.WorkflowID, record.OperationID)
	r.mu.Lock()
	defer r.mu.Unlock()
	prior, ok := r.work[key]
	if !ok || prior.LeaseOwner != record.LeaseOwner || prior.CompletedAt != nil {
		return ErrOperationConflict
	}
	prior.LeaseExpiresAt = record.LeaseExpiresAt
	prior.UpdatedAt = record.UpdatedAt
	r.work[key] = prior
	return nil
}

// CheckpointWork retains the latest safe in-memory operation checkpoint.
func (r *MemoryRepository) CheckpointWork(ctx context.Context, record api.ReleaseWorkflowWorkRecord) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("checkpoint workflow work: %w", err)
	}
	key := memoryWorkKey(record.OwnerID, record.WorkflowID, record.OperationID)
	r.mu.Lock()
	defer r.mu.Unlock()
	prior, ok := r.work[key]
	if !ok || prior.LeaseOwner != record.LeaseOwner || prior.CompletedAt != nil {
		return ErrOperationConflict
	}
	prior.LeaseExpiresAt = record.LeaseExpiresAt
	prior.Checkpoint = append([]byte(nil), record.Checkpoint...)
	prior.UpdatedAt = record.UpdatedAt
	r.work[key] = prior
	return nil
}

// CompleteWork retains the terminal checkpoint and closes its in-memory lease.
func (r *MemoryRepository) CompleteWork(ctx context.Context, record api.ReleaseWorkflowWorkRecord) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("complete workflow work: %w", err)
	}
	key := memoryWorkKey(record.OwnerID, record.WorkflowID, record.OperationID)
	r.mu.Lock()
	defer r.mu.Unlock()
	prior, ok := r.work[key]
	if !ok || prior.LeaseOwner != record.LeaseOwner || prior.CompletedAt != nil || record.CompletedAt == nil {
		return ErrOperationConflict
	}
	prior.LeaseExpiresAt = record.LeaseExpiresAt
	prior.Checkpoint = append([]byte(nil), record.Checkpoint...)
	prior.UpdatedAt = record.UpdatedAt
	completed := *record.CompletedAt
	prior.CompletedAt = &completed
	r.markOperationEffectsUnknown(record.OwnerID, record.WorkflowID, record.OperationID, completed)
	r.work[key] = prior
	return nil
}

func memoryIntentKey(ownerID string, workflowID api.WorkflowID, idempotencyKey string) string {
	return strings.TrimSpace(ownerID) + "\x00" + string(workflowID) + "\x00" + strings.TrimSpace(idempotencyKey)
}

func memoryEffectKey(ownerID string, workflowID api.WorkflowID, effectID string) string {
	return strings.TrimSpace(ownerID) + "\x00" + string(workflowID) + "\x00" + strings.TrimSpace(effectID)
}

func memoryWorkKey(ownerID string, workflowID api.WorkflowID, operationID api.WorkflowOperationID) string {
	return strings.TrimSpace(ownerID) + "\x00" + string(workflowID) + "\x00" + string(operationID)
}

func workflowOperationActive(status api.StageStatus) bool {
	return status == api.StageStatusQueued || status == api.StageStatusRunning
}

func cloneMemoryOperationRecord(record api.ReleaseWorkflowOperationRecord) api.ReleaseWorkflowOperationRecord {
	status, err := record.Status.Clone()
	if err == nil {
		record.Status = status
	}
	return record
}

func cloneState(state State) (State, error) {
	var cloned State
	payload, err := json.Marshal(state)
	if err != nil {
		return State{}, fmt.Errorf("clone workflow state: marshal: %w", err)
	}
	if err := json.Unmarshal(payload, &cloned); err != nil {
		return State{}, fmt.Errorf("clone workflow state: unmarshal: %w", err)
	}
	return cloned, nil
}

type privateResourceKey struct {
	ownerID    string
	workflowID api.WorkflowID
	resourceID string
}

type privateResourceEntry struct {
	value     any
	expiresAt time.Time
}

// MemoryPrivateResourceStore retains process-local, single-use workflow authority.
type MemoryPrivateResourceStore struct {
	mu       sync.Mutex
	entries  map[privateResourceKey]privateResourceEntry
	consumed map[privateResourceKey]struct{}
}

// NewMemoryPrivateResourceStore returns an empty process-local private store.
func NewMemoryPrivateResourceStore() *MemoryPrivateResourceStore {
	return &MemoryPrivateResourceStore{
		entries:  make(map[privateResourceKey]privateResourceEntry),
		consumed: make(map[privateResourceKey]struct{}),
	}
}

// Put retains one owner-scoped private resource.
func (s *MemoryPrivateResourceStore) Put(
	ownerID string,
	workflowID api.WorkflowID,
	resourceID string,
	value any,
	expiresAt time.Time,
) error {
	if expiresAt.IsZero() {
		return errors.New("private resource expiry is required")
	}
	return s.put(ownerID, workflowID, resourceID, value, expiresAt)
}

// PutWithoutExpiry retains a resource until it is explicitly invalidated.
func (s *MemoryPrivateResourceStore) PutWithoutExpiry(ownerID string, workflowID api.WorkflowID, resourceID string, value any) error {
	return s.put(ownerID, workflowID, resourceID, value, time.Time{})
}

func (s *MemoryPrivateResourceStore) put(
	ownerID string,
	workflowID api.WorkflowID,
	resourceID string,
	value any,
	expiresAt time.Time,
) error {
	key, err := newPrivateResourceKey(ownerID, workflowID, resourceID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries[key] = privateResourceEntry{value: value, expiresAt: expiresAt}
	delete(s.consumed, key)
	return nil
}

// Get returns an unconsumed, unexpired owner-scoped resource.
func (s *MemoryPrivateResourceStore) Get(
	ownerID string,
	workflowID api.WorkflowID,
	resourceID string,
	now time.Time,
) (any, error) {
	key, err := newPrivateResourceKey(ownerID, workflowID, resourceID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getLocked(key, now)
}

// Consume atomically returns and invalidates one single-use resource.
func (s *MemoryPrivateResourceStore) Consume(
	ownerID string,
	workflowID api.WorkflowID,
	resourceID string,
	now time.Time,
) (any, error) {
	key, err := newPrivateResourceKey(ownerID, workflowID, resourceID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	value, err := s.getLocked(key, now)
	if err != nil {
		return nil, err
	}
	delete(s.entries, key)
	s.consumed[key] = struct{}{}
	return value, nil
}

// Delete removes one resource without marking its single-use key consumed.
func (s *MemoryPrivateResourceStore) Delete(ownerID string, workflowID api.WorkflowID, resourceID string) {
	key, err := newPrivateResourceKey(ownerID, workflowID, resourceID)
	if err != nil {
		return
	}
	s.mu.Lock()
	entry, ok := s.entries[key]
	delete(s.entries, key)
	delete(s.consumed, key)
	s.mu.Unlock()
	if ok {
		releasePrivateResource(entry.value)
	}
}

func (s *MemoryPrivateResourceStore) getLocked(key privateResourceKey, now time.Time) (any, error) {
	if _, ok := s.consumed[key]; ok {
		return nil, ErrPrivateResourceConsumed
	}
	entry, ok := s.entries[key]
	if !ok {
		return nil, ErrPrivateResourceUnavailable
	}
	if !entry.expiresAt.IsZero() && !entry.expiresAt.After(now) {
		delete(s.entries, key)
		releasePrivateResource(entry.value)
		return nil, ErrPrivateResourceUnavailable
	}
	return entry.value, nil
}

// InvalidateWorkflow removes every private resource owned by one workflow.
func (s *MemoryPrivateResourceStore) InvalidateWorkflow(ownerID string, workflowID api.WorkflowID) {
	_ = s.InvalidateWorkflowExcept(ownerID, workflowID)
}

// InvalidateWorkflowExcept removes workflow resources except explicitly
// preserved IDs, including their existing expiry or consumed state.
func (s *MemoryPrivateResourceStore) InvalidateWorkflowExcept(
	ownerID string,
	workflowID api.WorkflowID,
	preservedResourceIDs ...string,
) error {
	ownerID = strings.TrimSpace(ownerID)
	preserved := make(map[privateResourceKey]struct{}, len(preservedResourceIDs))
	for _, resourceID := range preservedResourceIDs {
		key, err := newPrivateResourceKey(ownerID, workflowID, resourceID)
		if err == nil {
			preserved[key] = struct{}{}
		}
	}
	s.mu.Lock()
	resources := make([]any, 0)
	for key, entry := range s.entries {
		if key.ownerID == ownerID && key.workflowID == workflowID {
			if _, ok := preserved[key]; ok {
				continue
			}
			resources = append(resources, entry.value)
			delete(s.entries, key)
		}
	}
	for key := range s.consumed {
		if key.ownerID == ownerID && key.workflowID == workflowID {
			if _, ok := preserved[key]; ok {
				continue
			}
			delete(s.consumed, key)
		}
	}
	s.mu.Unlock()
	for _, resource := range resources {
		releasePrivateResource(resource)
	}
	return nil
}

// InvalidateAll models process restart by removing all private execution authority.
func (s *MemoryPrivateResourceStore) InvalidateAll() {
	s.mu.Lock()
	resources := make([]any, 0, len(s.entries))
	for _, entry := range s.entries {
		resources = append(resources, entry.value)
	}
	clear(s.entries)
	clear(s.consumed)
	s.mu.Unlock()
	for _, resource := range resources {
		releasePrivateResource(resource)
	}
}

func releasePrivateResource(value any) {
	if resource, ok := value.(interface{ Release() error }); ok {
		_ = resource.Release()
	}
}

func newPrivateResourceKey(ownerID string, workflowID api.WorkflowID, resourceID string) (privateResourceKey, error) {
	key := privateResourceKey{
		ownerID:    strings.TrimSpace(ownerID),
		workflowID: workflowID,
		resourceID: strings.TrimSpace(resourceID),
	}
	if key.ownerID == "" || key.workflowID == "" || key.resourceID == "" {
		return privateResourceKey{}, errors.New("private resource owner, workflow, and id are required")
	}
	return key, nil
}
