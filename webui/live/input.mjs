import fs from "node:fs";
import path from "node:path";
import { createHash, randomUUID } from "node:crypto";
import { expect } from "vitest";

const field = "metadata.commentary";
const revision = (current) =>
  current.corrections?.revision ?? current.inputReadiness.correctionRevision ?? 0;
const commentary = (current) => current.corrections?.corrections?.metadata?.Commentary;
const effective = (current) => current.release.release.Media.Commentary;
const factsHash = (current) =>
  createHash("sha256").update(JSON.stringify(current.release.release)).digest("hex");
const pending = (current) =>
  [
    ...(current.workflow.requiredActions || []),
    ...(current.continuation?.requiredActions || []),
  ].some((action) => !action.status || action.status === "pending");

function assertBoundary(current, lane, requirePrepared = true) {
  expect(current.workflow.id).toBe(lane.workflowId);
  for (const key of ["release", "inputReadiness", "factInstructions"]) {
    if (!requirePrepared && !current[key] && !current.workflow[key]) continue;
    expect(current.workflow[key]).toMatchObject({
      id: current[key].id,
      revision: current[key].revision,
    });
  }
  if (current.inputReadiness) {
    expect([...current.inputReadiness.selectedTrackerIds].sort()).toEqual(
      [...lane.trackerIds].sort(),
    );
  }
  for (const key of [
    "preflight",
    "projections",
    "dupes",
    "media",
    "descriptions",
    "dryRun",
    "uploadResult",
  ]) {
    expect(current[key], key).toBeFalsy();
  }
  for (const key of [
    "trackerPreflight",
    "trackerProjections",
    "dupes",
    "media",
    "descriptions",
    "dryRun",
    "uploadResult",
  ]) {
    expect(current.workflow[key], key).toBeFalsy();
  }
}

export async function verifyInput(runDir, phase, { api, handoff, results }) {
  const restart = phase === "input-restart";
  const retainedPath = path.join(runDir, "input-check-retained.private.json");
  let checkedCorrection = false;
  for (const lane of handoff.lanes.filter((lane) => lane.workflowId)) {
    const read = () => api("GetReleaseWorkflow", { workflowId: lane.workflowId });
    let current = await read();
    assertBoundary(current, lane);
    const result = (stage, status, reason, evidence = {}) =>
      results.push({ caseId: lane.caseId, laneId: lane.laneId, stage, status, reason, evidence });

    if (restart) {
      const retained = JSON.parse(fs.readFileSync(retainedPath, "utf8"));
      expect(retained.laneId).toBe(lane.laneId);
      expect(commentary(current)).toBe(false);
      expect(revision(current)).toBe(retained.revision);
      expect(factsHash(current)).toBe(retained.factsHash);
      result(
        "restart_input_correction",
        "pass",
        "retained_explicit_false_and_effective_facts_verified",
      );
      continue;
    }

    result("input_http", "pass", "input_authority_and_effect_boundary_verified", {
      readinessFields: current.inputReadiness.fields?.length || 0,
    });
    if (
      checkedCorrection ||
      lane.pendingFeedback ||
      pending(current) ||
      current.inputReadiness.status !== "completed"
    )
      continue;

    const patch = async (value) => {
      const before = revision(current);
      const correctionPatch = {
        expectedRevision: before,
        values: {
          Identity: {},
          ReleaseName: {},
          Metadata: value == null ? {} : { Commentary: value },
        },
        ...(value == null ? { resetFields: [{ field }] } : {}),
      };
      const deadline = Date.now() + 180_000;
      const idempotencyKey = randomUUID();
      let preparation = {
        ...lane.preparation,
        // Force restarts preparation before the correction patch is applied.
        Force: false,
        Instructions: {
          ...current.factInstructions.instructions,
          Identity: {},
          ReleaseName: {},
          Metadata: {},
          Category: undefined,
        },
        Search: { ...lane.preparation.Search, Skip: true },
      };
      let previousRevision;
      for (let transition = 0; transition < 12; transition++) {
        previousRevision = current.workflow.revision;
        current = await api("ContinueReleaseWorkflow", {
          idempotencyKey,
          authority: { workflowId: lane.workflowId, expectedRevision: previousRevision },
          goal: "input_ready",
          intent: {
            executionMode: handoff.executionMode,
            interaction: "unattended",
            trackerIds: lane.trackerIds,
            noSeed: true,
            skipRemoteDuplicates: true,
            preparation,
            ...(transition === 0 ? { correctionPatch } : {}),
          },
        });
        while (["queued", "running", "pending"].includes(current.operation?.status)) {
          if (Date.now() >= deadline) throw new Error("input_correction_deadline");
          current = await read();
        }
        assertBoundary(current, lane, false);
        if (pending(current) || current.operation?.status === "failed")
          throw new Error("input_correction_requires_resolution");
        if (current.workflow.revision === previousRevision) break;
        if (preparation) {
          preparation =
            current.release?.factInstructions?.id === current.factInstructions?.id &&
            current.release?.factInstructions?.revision === current.factInstructions?.revision
              ? undefined
              : { ...preparation, Instructions: current.factInstructions?.instructions };
        }
        if (Date.now() >= deadline) throw new Error("input_correction_deadline");
      }
      if (current.workflow.revision !== previousRevision)
        throw new Error("input_correction_transition_limit");
      assertBoundary(current, lane);
      expect(commentary(current) ?? null).toBe(value);
      if (value != null) expect(effective(current)).toBe(value);
      expect(revision(current)).toBe(before + 1);
    };

    try {
      // Observe Auto, then override it so neither a skipped write nor a skipped reset can pass.
      if (commentary(current) != null) await patch(null);
      const auto = effective(current);
      await patch(!auto);
      const savedRevision = revision(current);
      const savedFacts = factsHash(current);
      current = await read();
      assertBoundary(current, lane);
      expect(commentary(current)).toBe(!auto);
      expect(revision(current)).toBe(savedRevision);
      expect(factsHash(current)).toBe(savedFacts);
      await patch(null);
      expect(effective(current)).toBe(auto);
      await patch(false); // Deliberately retain false for the owned restart check.
      fs.writeFileSync(
        retainedPath,
        JSON.stringify({
          laneId: lane.laneId,
          revision: revision(current),
          factsHash: factsHash(current),
        }),
      );
      result("input_correction", "pass", "override_reset_and_false_retained", {
        revision: revision(current),
      });
      checkedCorrection = true;
    } finally {
      fs.writeFileSync(
        path.join(runDir, "snapshots", `${lane.laneId}.private.json`),
        JSON.stringify(current, null, 2),
      );
    }
  }
}
