import fs from "node:fs";
import path from "node:path";
import { randomUUID, createHash } from "node:crypto";
import { expect } from "vitest";
import {
  isJournaledImageURL,
  hostedImageDecodeURL,
  compareMediaOrder,
  screenshotLifecyclePlan,
  recaptureScreenshotProbe,
} from "../../scripts/live-testing/checks/helpers.cjs";
import { decodeImage } from "../../scripts/live-testing/checks/http.cjs";

export async function verifyMedia(runDir, phase, check) {
  const { api, handoff, results } = check;
  const hostedOnly = phase === "hosted";
  const restartOnly = phase === "restart";
  const sheet = [];
  const imagesDir = path.join(runDir, restartOnly ? "check-images-restart" : "check-images");
  fs.mkdirSync(imagesDir, { recursive: true });
  let lifecycleAttempted = false;
  let allMediaSkipped = handoff.lanes.some((lane) => lane.workflowId);
  const journal = hostedOnly
    ? fs
        .readFileSync(path.join(runDir, "image-effects.private.jsonl"), "utf8")
        .split("\n")
        .filter((line) => line.trim())
        .map((line) => JSON.parse(line))
        .filter((record) => record.kind === "uploaded")
    : [];
  const journaledURLs = new Set(journal.flatMap((record) => record.urls || []));
  try {
    for (const lane of handoff.lanes.filter((lane) => lane.workflowId)) {
      let current = await api("GetReleaseWorkflow", { workflowId: lane.workflowId });
      expect(current.workflow.id).toBe(lane.workflowId);
      allMediaSkipped &&= current.media?.status === "skipped";
      const local = (current.media?.artifacts || []).filter(
        (artifact) => artifact.kind === "screenshot",
      );
      if (hostedOnly) {
        const hosted = (current.media?.artifacts || []).filter(
          (artifact) => artifact.kind === "hosted_image" && artifact.url,
        );
        expect(hosted.length, "journaled_hosted_images_required").toBeGreaterThan(0);
        const sourcePath = current.release.release.Source.SourcePath;
        const history = await api("GetHistoryOverview", { SourcePath: sourcePath });
        expect(history.SourcePath, "hosted_history_source_mismatch").toBe(sourcePath);
        const imageURLs = new Map();
        for (const artifact of hosted) {
          expect(
            local.some((image) => image.id === artifact.source),
            "hosted_source_artifact_missing",
          ).toBe(true);
          const attempts = current.media.hostAttempts.filter(
            (attempt) =>
              attempt.status === "completed" &&
              attempt.host === artifact.host &&
              attempt.artifactIds.includes(artifact.source) &&
              attempt.results.some(
                (result) =>
                  result.id === artifact.id &&
                  result.source === artifact.source &&
                  result.url === artifact.url,
              ),
          );
          expect(attempts.length, "unique_completed_hosted_attempt_required").toBe(1);
          const imageURL = hostedImageDecodeURL(artifact, history.UploadedImages || [], journal);
          expect(imageURL, "typed_journaled_hosted_image_missing").not.toBe("");
          imageURLs.set(artifact.id, imageURL);
        }
        for (const artifact of hosted) {
          expect(
            isJournaledImageURL(artifact.url, journaledURLs),
            "hosted_image_not_in_run_journal",
          ).toBe(true);
          await decodeImage(await check.hostedImage(imageURLs.get(artifact.id), journaledURLs));
        }
        // A fresh read must keep each publication bound to the journaled URL that was decoded.
        const binding = (artifacts) =>
          artifacts
            .filter((artifact) => artifact.kind === "hosted_image" && artifact.url)
            .map(({ id, source, host, url }) => ({ id, source, host, url }))
            .sort((a, b) => a.id.localeCompare(b.id));
        current = await api("GetReleaseWorkflow", { workflowId: lane.workflowId });
        expect(binding(current.media.artifacts), "hosted_publication_changed").toEqual(
          binding(hosted),
        );
        results.push({
          caseId: lane.caseId,
          laneId: lane.laneId,
          stage: "hosted_preview",
          status: "pass",
          reason: "journaled_images_decode_and_publications_persist",
          evidence: { hosted: hosted.length },
        });
        continue;
      }
      if (!local.length) continue;
      let decoded = 0;
      const frames = new Set();
      const imageHashes = new Set();
      let duplicateBytes = 0;
      let observedFrameIdentities = 0;
      for (const [index, artifact] of local.entries()) {
        const pixels = await decodeImage(await check.localImage(current, artifact));
        const { bytes } = pixels;
        const sha256 = createHash("sha256").update(bytes).digest("hex");
        if (imageHashes.has(sha256)) duplicateBytes++;
        imageHashes.add(sha256);
        if (artifact.width) expect(pixels.width).toBe(artifact.width);
        if (artifact.height) expect(pixels.height).toBe(artifact.height);
        const sourceRatio = lane.sourceDisplayAspect;
        if (sourceRatio)
          expect(
            Math.abs(pixels.width / pixels.height - sourceRatio) / sourceRatio,
            "display_aspect_ratio_changed",
          ).toBeLessThan(0.025);
        if (
          typeof artifact.timestampSeconds === "number" &&
          Number.isFinite(artifact.timestampSeconds)
        ) {
          const frame = `${artifact.source || ""}|${artifact.timestampSeconds}`;
          expect(frames.has(frame), "duplicate_source_frame").toBe(false);
          frames.add(frame);
          observedFrameIdentities++;
        }
        const filename = `${lane.laneId}-${index + 1}.${pixels.extension}`;
        fs.writeFileSync(path.join(imagesDir, filename), bytes);
        sheet.push(
          `<figure><img src="check-images/${filename}"><figcaption>${lane.caseId} / ${lane.laneId} / ${index + 1} / ${pixels.width}×${pixels.height}</figcaption></figure>`,
        );
        decoded++;
      }
      results.push({
        caseId: lane.caseId,
        laneId: lane.laneId,
        stage: "image_decode",
        status: "pass",
        reason: "pixels_and_dimensions_verified",
        evidence: { decoded },
      });
      results.push({
        caseId: lane.caseId,
        laneId: lane.laneId,
        stage: "frame_identity",
        status: observedFrameIdentities === decoded ? "pass" : "inconclusive",
        reason:
          observedFrameIdentities === decoded
            ? "retained_source_timestamps_unique"
            : "frame_identity_metadata_incomplete",
        evidence: { observed: observedFrameIdentities, decoded },
      });
      results.push({
        caseId: lane.caseId,
        laneId: lane.laneId,
        stage: "frame_content",
        status: duplicateBytes ? "inconclusive" : "pass",
        reason: duplicateBytes
          ? "identical_image_bytes_require_visual_review"
          : "image_bytes_distinct",
        evidence: { decoded, duplicateBytes },
      });
      if (restartOnly) {
        results.push({
          caseId: lane.caseId,
          laneId: lane.laneId,
          stage: "restart_media_decode",
          status: "pass",
          reason: "retained_images_decode_after_server_restart",
          evidence: { decoded },
        });
        continue;
      }
      if (lane.pendingFeedback) {
        results.push({
          caseId: lane.caseId,
          laneId: lane.laneId,
          stage: "selection_lifecycle",
          status: "needs_input",
          reason: "pending_feedback_authority_preserved",
          evidence: {},
        });
        continue;
      }
      const mutation = (method, extra) =>
        api(method, {
          workflowId: current.workflow.id,
          expectedRevision: current.workflow.revision,
          media: { id: current.media.id, revision: current.media.revision },
          idempotencyKey: randomUUID(),
          ...extra,
        });
      const originalSelected = local
        .filter((artifact) => artifact.selected)
        .map((artifact) => artifact.id);
      const originalOrder = [...local].sort(compareMediaOrder).map((artifact) => artifact.id);
      const id = local[0].id;
      const wasSelected = originalSelected.includes(id);
      // Retained authority is refreshed after every selection mutation.
      current = await mutation("SetReleaseWorkflowMediaSelection", {
        artifactIds: [id],
        selected: !wasSelected,
      });
      expect(current.media.artifacts.find((artifact) => artifact.id === id).selected).toBe(
        !wasSelected,
      );
      if (originalOrder.length === 1) {
        current = await mutation("SetReleaseWorkflowMediaSelection", {
          artifactIds: [id],
          selected: wasSelected,
        });
      } else {
        current = await mutation("ReorderReleaseWorkflowMedia", {
          artifactIds: [...originalOrder].reverse(),
        });
        expect(
          current.media.artifacts
            .filter((artifact) => artifact.kind === "screenshot")
            .sort(compareMediaOrder)
            .map((artifact) => artifact.id),
        ).toEqual([...originalOrder].reverse());
        current = await mutation("ReorderReleaseWorkflowMedia", { artifactIds: originalOrder });
        // Reorder selects every listed ID, which also restores the probe; deselect afterwards.
        const unselected = originalOrder.filter(
          (artifactId) => !originalSelected.includes(artifactId),
        );
        if (unselected.length)
          current = await mutation("SetReleaseWorkflowMediaSelection", {
            artifactIds: unselected,
            selected: false,
          });
      }
      current = await api("GetReleaseWorkflow", { workflowId: lane.workflowId });
      expect(
        current.media.artifacts
          .filter((artifact) => artifact.kind === "screenshot" && artifact.selected)
          .map((artifact) => artifact.id)
          .sort(),
      ).toEqual([...originalSelected].sort());
      expect(
        current.media.artifacts
          .filter((artifact) => artifact.kind === "screenshot")
          .sort(compareMediaOrder)
          .map((artifact) => artifact.id),
      ).toEqual(originalOrder);
      fs.writeFileSync(
        path.join(runDir, "snapshots", `${lane.laneId}.private.json`),
        JSON.stringify(current, null, 2),
      );
      results.push({
        caseId: lane.caseId,
        laneId: lane.laneId,
        stage: "selection_lifecycle",
        status: "pass",
        reason: "select_deselect_reorder_restored_on_fresh_read",
        evidence: { artifacts: originalOrder.length },
      });
      if (!lifecycleAttempted) {
        const plan = screenshotLifecyclePlan(
          current.media.artifacts,
          await api("GetReleaseWorkflowMediaPlan", { workflowId: lane.workflowId }),
        );
        if (!plan) {
          results.push({
            caseId: lane.caseId,
            laneId: lane.laneId,
            stage: "screenshot_delete_recapture",
            status: "inconclusive",
            reason: "source_frame_plan_unavailable",
          });
        } else {
          lifecycleAttempted = true;
          const active = (value) =>
            ["queued", "running", "pending"].includes(value.operation?.status);
          const pending = (value) =>
            [
              ...(value.workflow.requiredActions || []),
              ...(value.continuation?.requiredActions || []),
              ...(value.media?.requiredActions || []),
            ].some((action) => !action.status || action.status === "pending");
          const deadline = Date.now() + 180000;
          const wait = async () => {
            while (active(current)) {
              if (Date.now() >= deadline) throw new Error("live_capture_deadline");
              await new Promise((resolve) => setTimeout(resolve, 500));
              current = await api("GetReleaseWorkflow", { workflowId: lane.workflowId });
            }
          };
          const capture = async (selections, cancel) => {
            if (pending(current)) return "needs_input";
            const idempotencyKey = randomUUID();
            const previousOperation = current.operation?.id;
            for (let transition = 0; transition < 12; transition++) {
              if (Date.now() >= deadline) throw new Error("live_capture_deadline");
              const revision = current.workflow.revision;
              current = await api("ContinueReleaseWorkflow", {
                idempotencyKey,
                goal: "media_ready",
                authority: { workflowId: current.workflow.id, expectedRevision: revision },
                intent: {
                  executionMode: handoff.executionMode,
                  interaction: "unattended",
                  trackerIds: lane.trackerIds,
                  noSeed: true,
                  skipRemoteDuplicates: Boolean(handoff.skipRemoteDuplicates),
                  media: {
                    screenshotCount: selections.length,
                    purpose: "final",
                    selections,
                    captureDvdMenus: false,
                  },
                },
              });
              if (
                cancel &&
                current.operation?.command === "capture_media" &&
                current.operation.id !== previousOperation
              ) {
                if (active(current))
                  await api("CancelReleaseWorkflowOperation", {
                    workflowId: lane.workflowId,
                    operationId: current.operation.id,
                  });
                await wait();
                if (pending(current)) return "needs_input";
                return ["canceled", "failed"].includes(current.operation?.status)
                  ? current.operation.status
                  : "completed_before_cancel";
              }
              await wait();
              if (pending(current)) return "needs_input";
              if (current.workflow.revision === revision)
                return cancel ? "completed_before_cancel" : "completed";
            }
            throw new Error("live_capture_transition_limit");
          };
          try {
            const previousFingerprint = current.media.captureFingerprint;
            const captured = await recaptureScreenshotProbe(
              plan,
              capture,
              () => current.media.artifacts,
              async (id) => {
                current = await mutation("DeleteReleaseWorkflowMedia", { artifactIds: [id] });
              },
            );
            for (const original of plan.local) {
              const retained = current.media.artifacts.find(
                (artifact) => artifact.id === original.id,
              );
              expect(retained, "original_frame_lost_during_probe").toBeTruthy();
              expect([retained.selected, retained.order ?? 0, retained.timestampSeconds]).toEqual([
                original.selected,
                original.order ?? 0,
                original.timestampSeconds,
              ]);
            }
            if (captured.status === "needs_input") {
              results.push({
                caseId: lane.caseId,
                laneId: lane.laneId,
                stage: "screenshot_delete_recapture",
                status: "needs_input",
                reason: "recapture_requires_typed_action",
              });
              results.push({
                caseId: lane.caseId,
                laneId: lane.laneId,
                stage: "screenshot_cancellation",
                status: "needs_input",
                reason: "recapture_requires_typed_action",
              });
              results.push({
                caseId: lane.caseId,
                laneId: lane.laneId,
                stage: "screenshot_lifecycle_restore",
                status: "needs_input",
                reason: "pending_feedback_authority_preserved",
              });
            } else {
              const replacement = current.media.artifacts.find(
                (artifact) => artifact.kind === "screenshot" && artifact.index === plan.probeIndex,
              );
              expect(replacement, "replacement_frame_missing").toBeTruthy();
              expect(replacement.id).not.toBe(captured.deletedID);
              expect(replacement.timestampSeconds).toBeCloseTo(plan.timestamp, 3);
              expect(current.media.captureFingerprint).not.toBe(previousFingerprint);
              await decodeImage(await check.localImage(current, replacement));
              results.push({
                caseId: lane.caseId,
                laneId: lane.laneId,
                stage: "screenshot_delete_recapture",
                status: "pass",
                reason: "deleted_slot_recaptured_at_new_timestamp_and_decoded",
              });
              const cancellation = await capture([...plan.selections, plan.cancelSelection], true);
              const [status, reason] = {
                canceled: ["pass", "single_capture_canceled"],
                failed: ["fail", "capture_failed"],
                needs_input: ["needs_input", "capture_requires_typed_action"],
              }[cancellation] ?? ["inconclusive", "capture_completed_before_cancel"];
              results.push({
                caseId: lane.caseId,
                laneId: lane.laneId,
                stage: "screenshot_cancellation",
                status,
                reason,
              });
              if (cancellation === "needs_input") {
                results.push({
                  caseId: lane.caseId,
                  laneId: lane.laneId,
                  stage: "screenshot_lifecycle_restore",
                  status: "needs_input",
                  reason: "pending_feedback_authority_preserved",
                });
                continue;
              }
              // Remove probe frames and preserve the original artifact identities.
              const intended = plan.local.map((old) =>
                current.media.artifacts.find((artifact) => artifact.id === old.id),
              );
              expect(intended.every(Boolean), "retained_slot_missing_after_cancel").toBe(true);
              const intendedIDs = intended.map((artifact) => artifact.id);
              const extra = current.media.artifacts
                .filter(
                  (artifact) =>
                    artifact.kind === "screenshot" && !intendedIDs.includes(artifact.id),
                )
                .map((artifact) => artifact.id);
              if (extra.length)
                current = await mutation("DeleteReleaseWorkflowMedia", { artifactIds: extra });
              // Reorder selects every listed ID, so restore deselections afterwards.
              current = await mutation("ReorderReleaseWorkflowMedia", { artifactIds: intendedIDs });
              const unselected = intendedIDs.filter((_, index) => !plan.local[index].selected);
              if (unselected.length)
                current = await mutation("SetReleaseWorkflowMediaSelection", {
                  artifactIds: unselected,
                  selected: false,
                });
              current = await api("GetReleaseWorkflow", { workflowId: lane.workflowId });
              expect(
                current.media.artifacts
                  .filter((artifact) => artifact.kind === "screenshot")
                  .sort(compareMediaOrder)
                  .map((artifact) => artifact.id),
              ).toEqual(intendedIDs);
              expect(
                current.media.artifacts
                  .filter((artifact) => artifact.kind === "screenshot" && artifact.selected)
                  .map((artifact) => artifact.id)
                  .sort(),
              ).toEqual(
                intended
                  .filter((artifact, index) => plan.local[index].selected)
                  .map((artifact) => artifact.id)
                  .sort(),
              );
              results.push({
                caseId: lane.caseId,
                laneId: lane.laneId,
                stage: "screenshot_lifecycle_restore",
                status: "pass",
                reason: "intended_slots_selection_and_order_retained",
              });
            }
          } finally {
            fs.writeFileSync(
              path.join(runDir, "snapshots", `${lane.laneId}.private.json`),
              JSON.stringify(current, null, 2),
            );
          }
        }
      } else
        results.push({
          caseId: lane.caseId,
          laneId: lane.laneId,
          stage: "screenshot_delete_recapture",
          status: "not_applicable",
          reason: "single_lifecycle_probe_already_attempted",
        });
    }
    if (!restartOnly && !hostedOnly && !lifecycleAttempted) {
      results.push({
        caseId: "",
        laneId: "",
        stage: "screenshot_cancellation",
        status: allMediaSkipped ? "not_applicable" : "inconclusive",
        reason: allMediaSkipped ? "tracker_images_not_required" : "no_eligible_lifecycle_workflow",
      });
    }
  } finally {
    if (!hostedOnly && !restartOnly)
      fs.writeFileSync(
        path.join(runDir, "contact-sheet.private.html"),
        `<!doctype html><meta charset="utf-8"><title>Private live capture review</title><style>body{background:#111;color:#eee;font:16px sans-serif}main{display:grid;grid-template-columns:repeat(2,minmax(0,1fr))}figure{margin:12px}img{width:100%;height:auto}figcaption{padding:8px}</style><h1>Private capture review</h1><p>Review tone mapping, deinterlacing, crop, source scene, and frame choice. Automated decoding does not establish visual quality.</p><main>${sheet.join("")}</main>`,
      );
  }
}
