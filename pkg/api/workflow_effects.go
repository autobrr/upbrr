// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// WorkflowExternalEffectKind identifies an externally visible side effect.
type WorkflowExternalEffectKind string

const (
	WorkflowExternalEffectTrackerSubmission WorkflowExternalEffectKind = "tracker_submission"
	WorkflowExternalEffectClientInjection   WorkflowExternalEffectKind = "client_injection"
	WorkflowExternalEffectImageHosting      WorkflowExternalEffectKind = "image_hosting"
)

// WorkflowExternalEffect identifies one exact external semantic attempt.
type WorkflowExternalEffect struct {
	Kind                WorkflowExternalEffectKind
	ScopeID             string
	SemanticFingerprint WorkflowFingerprint
	// Submission is required for tracker submissions admitted by an active
	// input workflow. It carries the exact scoped content and site authority.
	Submission *SubmissionFenceAuthority
}

// WorkflowExternalEffectReceipt identifies a previously persisted attempt.
// A newly admitted Begin grants completion authority. A receipt accompanying
// ErrReleaseWorkflowEffectOutcomeUnknown only identifies a local blocker for
// reconciliation; callers must not submit or complete that denied attempt.
type WorkflowExternalEffectReceipt struct {
	EffectID string
	// OperationID binds retained protocol evidence to the attempt's originating operation.
	OperationID WorkflowOperationID
	// AlreadySucceeded tells the caller to reuse the prior result instead of repeating the external effect.
	AlreadySucceeded bool
}

// WorkflowExternalEffectReporter persists attempt fences around side effects.
type WorkflowExternalEffectReporter interface {
	Begin(context.Context, WorkflowExternalEffect) (WorkflowExternalEffectReceipt, error)
	Complete(context.Context, WorkflowExternalEffectReceipt, bool) error
}

type workflowExternalEffectReporterContextKey struct{}

// WorkflowExternalEffectReporterFromContext returns the current operation's
// reporter so domain owners can add checks without replacing its durable fence.
func WorkflowExternalEffectReporterFromContext(ctx context.Context) (WorkflowExternalEffectReporter, bool) {
	reporter, ok := ctx.Value(workflowExternalEffectReporterContextKey{}).(WorkflowExternalEffectReporter)
	return reporter, ok
}

// WithWorkflowExternalEffectReporter installs one operation-scoped effect fence.
func WithWorkflowExternalEffectReporter(
	ctx context.Context,
	reporter WorkflowExternalEffectReporter,
) context.Context {
	if ctx == nil || reporter == nil {
		return ctx
	}
	return context.WithValue(ctx, workflowExternalEffectReporterContextKey{}, reporter)
}

// BeginWorkflowExternalEffect durably fences one external attempt when the
// current workflow operation installed a reporter. Invalid effect authority is rejected first.
// Without a reporter, effects lacking submission authority return an empty receipt;
// effects carrying submission authority require a reporter.
// ErrReleaseWorkflowEffectOutcomeUnknown may accompany the blocking local receipt
// for reconciliation, but never authorizes submission or completion.
func BeginWorkflowExternalEffect(
	ctx context.Context,
	effect WorkflowExternalEffect,
) (WorkflowExternalEffectReceipt, error) {
	if err := validateWorkflowExternalEffect(effect); err != nil {
		return WorkflowExternalEffectReceipt{}, err
	}
	reporter, _ := ctx.Value(workflowExternalEffectReporterContextKey{}).(WorkflowExternalEffectReporter)
	if reporter == nil {
		if effect.Submission != nil {
			return WorkflowExternalEffectReceipt{}, errors.New("workflow submission fence reporter is required")
		}
		return WorkflowExternalEffectReceipt{}, nil
	}
	receipt, err := reporter.Begin(ctx, effect)
	if err != nil {
		if errors.Is(err, ErrReleaseWorkflowEffectOutcomeUnknown) {
			return receipt, fmt.Errorf("workflow external effect begin: %w", err)
		}
		return WorkflowExternalEffectReceipt{}, fmt.Errorf("workflow external effect begin: %w", err)
	}
	return receipt, nil
}

// CompleteWorkflowExternalEffect persists a known success or failure receipt.
// Empty receipts, already-succeeded attempts, and absent reporters are no-ops;
// an uncertain remote outcome must not be reported as a known failure.
func CompleteWorkflowExternalEffect(
	ctx context.Context,
	receipt WorkflowExternalEffectReceipt,
	succeeded bool,
) error {
	if strings.TrimSpace(receipt.EffectID) == "" || receipt.AlreadySucceeded {
		return nil
	}
	reporter, _ := ctx.Value(workflowExternalEffectReporterContextKey{}).(WorkflowExternalEffectReporter)
	if reporter == nil {
		return nil
	}
	if err := reporter.Complete(ctx, receipt, succeeded); err != nil {
		return fmt.Errorf("workflow external effect complete: %w", err)
	}
	return nil
}

type evaluationClockContextKey struct{}

// WithEvaluationClock installs a workflow clock used for time-sensitive policy
// evaluation and pre-submission expiry rechecks.
func WithEvaluationClock(ctx context.Context, now func() time.Time) context.Context {
	if ctx == nil || now == nil {
		return ctx
	}
	return context.WithValue(ctx, evaluationClockContextKey{}, now)
}

// EvaluationTimeFromContext returns the injected workflow clock time in UTC,
// falling back to time.Now().UTC() when no clock is bound to ctx.
func EvaluationTimeFromContext(ctx context.Context) time.Time {
	if ctx != nil {
		if clock, ok := ctx.Value(evaluationClockContextKey{}).(func() time.Time); ok && clock != nil {
			return clock().UTC()
		}
	}
	return time.Now().UTC()
}

// HasEvaluationClock reports whether ctx carries an injected evaluation clock.
func HasEvaluationClock(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	clock, ok := ctx.Value(evaluationClockContextKey{}).(func() time.Time)
	return ok && clock != nil
}

func validateWorkflowExternalEffect(effect WorkflowExternalEffect) error {
	switch effect.Kind {
	case WorkflowExternalEffectTrackerSubmission, WorkflowExternalEffectClientInjection, WorkflowExternalEffectImageHosting:
	case "":
		return errors.New("workflow external effect kind is required")
	default:
		return fmt.Errorf("unsupported workflow external effect kind %q", effect.Kind)
	}
	if strings.TrimSpace(effect.ScopeID) == "" || effect.SemanticFingerprint == "" {
		return errors.New("workflow external effect scope and semantic fingerprint are required")
	}
	if effect.Submission != nil {
		if effect.Kind != WorkflowExternalEffectTrackerSubmission {
			return errors.New("submission fence is only valid for tracker submission")
		}
		if err := effect.Submission.ValidateSubmission(); err != nil {
			return fmt.Errorf("workflow external effect submission fence: %w", err)
		}
	}
	return nil
}
