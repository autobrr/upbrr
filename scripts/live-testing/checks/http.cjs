const fs = require('node:fs');
const path = require('node:path');
const { execFileSync, spawnSync } = require('node:child_process');
const { createRequestPacer, isJournaledImageURL } = require('./helpers.cjs');

const origin = 'http://127.0.0.1:7480';

function openLiveCheck(runDir, phase) {
  const privateRoot = fs.realpathSync(path.join(process.env.LOCALAPPDATA, 'upbrr-live-testing', 'runs')) + path.sep;
  if (!runDir || !path.isAbsolute(runDir)) throw new Error('live_run_directory_required');
  if (!fs.realpathSync(runDir).toLowerCase().startsWith(privateRoot.toLowerCase())) throw new Error('private_run_directory_required');
  if (!['local', 'hosted', 'restart', 'input', 'input-restart'].includes(phase)) throw new Error('live_check_phase_invalid');
  if (fs.existsSync(path.join(runDir, 'cleanup-started'))) throw new Error('cleanup_already_started');

  const handoff = JSON.parse(fs.readFileSync(path.join(runDir, 'checks.private.json'), 'utf8'));
  if (handoff.baseURL !== origin || !Number.isSafeInteger(handoff.process.pid) || handoff.process.pid <= 0 ||
      !Number.isSafeInteger(handoff.remainingRequests) || handoff.remainingRequests < 0 ||
      !Array.isArray(handoff.lanes) || !handoff.lanes.every(lane =>
        /^lane-[0-9]+$/.test(lane.laneId) && /^[A-Z0-9-]+$/.test(lane.caseId)) ||
      !Array.isArray(handoff.cookies)) {
    throw new Error('live_handoff_invalid');
  }
  const input = phase === 'input' || phase === 'input-restart';
  if (input !== (handoff.suite === 'Input') || (input && (handoff.imageUploadLimit !== 0 || !handoff.skipRemoteDuplicates))) {
    throw new Error('input_handoff_policy_invalid');
  }
  const command = `$p=Get-Process -Id ${handoff.process.pid} -ErrorAction Stop; $owners=@(Get-NetTCPConnection -State Listen -LocalPort 7480 | Select-Object -ExpandProperty OwningProcess -Unique); @{path=$p.Path;startTicks=$p.StartTime.ToUniversalTime().Ticks;owners=$owners}|ConvertTo-Json -Compress`;
  const state = JSON.parse(execFileSync('pwsh', ['-NoProfile', '-EncodedCommand', Buffer.from(command, 'utf16le').toString('base64')], { windowsHide: true, encoding: 'utf8', timeout: 10_000 }));
  if (state.path !== handoff.process.path || state.startTicks !== handoff.process.startTicks ||
      state.owners.length !== 1 || state.owners[0] !== handoff.process.pid) {
    throw new Error('live_process_identity_mismatch');
  }

  const methods = new Set(['GetApplicationInfo', 'GetReleaseWorkflow']);
  if (phase === 'input') methods.add('ContinueReleaseWorkflow');
  if (phase === 'hosted') methods.add('GetHistoryOverview');
  if (phase === 'local') {
    for (const method of [
      'SetReleaseWorkflowMediaSelection', 'ReorderReleaseWorkflowMedia',
      'DeleteReleaseWorkflowMedia', 'GetReleaseWorkflowMediaPlan',
      'ContinueReleaseWorkflow', 'CancelReleaseWorkflowOperation',
    ]) methods.add(method);
  }

  const prefix = phase === 'local' ? 'checks' : `checks-${phase}`;
  const pace = createRequestPacer();
  const results = [];
  const cookie = handoff.cookies.map(({ name, value }) => `${name}=${value}`).join('; ');
  let requests = 0;
  let csrf;
  const writeCount = () => fs.writeFileSync(path.join(runDir, `${prefix}-requests.private.json`), JSON.stringify({ requests }));
  writeCount();
  const request = async (url, init) => {
    if (requests >= handoff.remainingRequests) throw new Error('live_check_request_budget_exhausted');
    requests++;
    writeCount();
    await pace();
    let response;
    try {
      response = await fetch(url, { ...init, redirect: 'error', signal: AbortSignal.timeout(60_000) });
    } catch {
      throw new Error('live_check_request_failed');
    }
    if (!response.ok) throw new Error(`live_check_http_${response.status}`);
    return response;
  };
  return {
    handoff,
    results,
    async authenticate() {
      const status = await request(new URL('/api/auth/status', origin), { headers: { Cookie: cookie } });
      const auth = await status.json();
      if (!auth.authenticated || !auth.csrfToken) throw new Error('live_check_not_authenticated');
      csrf = auth.csrfToken;
    },
    async api(method, body = {}) {
      if (!csrf || !methods.has(method)) throw new Error('live_check_method_invalid');
      if (input && method === 'ContinueReleaseWorkflow' &&
          (body.goal !== 'input_ready' || (body.intent?.preparation && !body.intent.preparation.Search?.Skip) ||
            !body.intent?.noSeed || !body.intent?.skipRemoteDuplicates)) {
        throw new Error('input_check_crossed_effect_boundary');
      }
      if (method === 'ContinueReleaseWorkflow' && !input && (phase !== 'local' || body.goal !== 'media_ready' || !body.intent?.noSeed)) {
        throw new Error('media_check_crossed_effect_boundary');
      }
      const response = await request(new URL(`/api/app/${method}`, origin), {
        method: 'POST',
        body: JSON.stringify(body),
        headers: { Origin: origin, Cookie: cookie, 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
      });
      return response.json();
    },
    async localImage(current, artifact) {
      if (input || phase === 'hosted') throw new Error('live_check_local_image_not_allowed');
      const query = new URLSearchParams({
        workflowId: current.workflow.id, mediaId: current.media.id,
        mediaRevision: String(current.media.revision), artifactId: artifact.id,
      });
      return request(new URL(`/api/app/release-workflow-media?${query}`, origin), { headers: { Cookie: cookie } });
    },
    async hostedImage(url, journaledURLs) {
      if (phase !== 'hosted' || !isJournaledImageURL(url, journaledURLs)) throw new Error('hosted_image_not_in_run_journal');
      return request(url);
    },
    writeResults() {
      fs.writeFileSync(path.join(runDir, `${prefix}-results.json`), JSON.stringify({ requests, results }, null, 2));
    },
  };
}

async function decodeImage(response) {
  const type = response.headers.get('content-type')?.split(';')[0];
  const formats = new Map([['image/png', ['png', 'png']], ['image/jpeg', ['mjpeg', 'jpg']], ['image/webp', ['webp', 'webp']]]);
  if (!formats.has(type)) throw new Error('live_image_content_type_invalid');
  const [codec, extension] = formats.get(type);
  const bytes = Buffer.from(await response.arrayBuffer());
  const decoded = spawnSync('ffmpeg', [
    '-hide_banner', '-nostdin', '-loglevel', 'info', '-xerror', '-threads', '1', '-f', 'image2pipe',
    '-c:v', codec, '-i', 'pipe:0', '-frames:v', '1', '-vf', 'showinfo', '-f', 'null', '-',
  ], { input: bytes, encoding: 'utf8', timeout: 15_000, windowsHide: true });
  const size = decoded.stderr?.match(/\bs:(\d+)x(\d+)\b/);
  if (decoded.status !== 0 || !size || Number(size[1]) <= 0 || Number(size[2]) <= 0) {
    throw new Error('live_image_decode_failed');
  }
  return { bytes, extension, width: Number(size[1]), height: Number(size[2]) };
}

module.exports = { openLiveCheck, decodeImage };
