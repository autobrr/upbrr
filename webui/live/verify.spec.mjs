import { expect, test } from "vitest";
import { openLiveCheck } from "../../scripts/live-testing/checks/http.cjs";
import { verifyInput } from "./input.mjs";
import { verifyMedia } from "./media.mjs";

test("checks the owned live runtime and retained resources", async () => {
  const runDir = process.env.UPBRR_LIVE_RUN_DIR;
  const phase = process.env.UPBRR_LIVE_CHECK_PHASE;
  const check = openLiveCheck(runDir, phase);
  try {
    await check.authenticate();
    const info = await check.api("GetApplicationInfo");
    expect(info.buildIdentifier).toBe(check.handoff.buildIdentifier);
    expect(info.testRuntime).toMatchObject({
      mode: "live_test",
      runId: check.handoff.runId,
      trackerSubmissionAllowed: false,
      clientMutationAllowed: false,
      imageUploadsRequireJournal: true,
      imageUploadLimit: check.handoff.imageUploadLimit,
    });
    if (check.handoff.suite === "Input") await verifyInput(runDir, phase, check);
    else await verifyMedia(runDir, phase, check);
  } finally {
    check.writeResults();
  }
});
