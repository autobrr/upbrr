// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import type { OperationFailure } from "../types";

type EventCallback = (payload: unknown) => void;
type EventConnectionCallback = () => void;
type SessionLossReason = "lost" | "changed";
type AppRequestOptions = Readonly<{
  signal?: AbortSignal;
  correlationID?: string;
}>;
type AppRequestHandler = (
  method: string,
  body?: unknown,
  options?: AppRequestOptions,
) => Promise<unknown>;

declare global {
  interface Window {
    __UPBRR_BASE_URL__?: string;
  }
}

const callbacks = new Map<string, Set<EventCallback>>();
const eventConnectionCallbacks = new Set<EventConnectionCallback>();
const sessionLossCallbacks = new Set<(reason: SessionLossReason) => void>();
let notifiedSessionLoss: SessionLossReason | null = null;
let eventStreamController: AbortController | null = null;
let eventStreamReconnectTimer: ReturnType<typeof setTimeout> | null = null;
let csrfToken = "";
let caseInsensitivePaths = navigator.platform.toLowerCase().startsWith("win");
let testAppRequestHandler: AppRequestHandler | null = null;

/** Guidance when another tab has replaced the active browser session. */
export const sessionChangedMessage =
  "Web session changed in another tab. Reload this tab to continue with the active login.";

class SessionChangedError extends Error {}

const notifySessionLoss = (reason: SessionLossReason) => {
  if (notifiedSessionLoss) return;
  notifiedSessionLoss = reason;
  sessionLossCallbacks.forEach((callback) => callback(reason));
};

const parseJSONResponse = async <T>(response: Response): Promise<T | null> => {
  const text = await response.text();
  if (!text.trim()) return null;
  return JSON.parse(text) as T;
};

/** Stable domain failure returned by an accepted application operation. */
class OperationFailureError extends Error {
  readonly failure: OperationFailure;

  constructor(failure: OperationFailure) {
    super(
      failure.Recovery && failure.Recovery !== "none"
        ? `${failure.Message} Recovery: ${failure.Recovery.replaceAll("_", " ")}.`
        : failure.Message,
    );
    this.name = "OperationFailureError";
    this.failure = failure;
  }
}

const isAuthFailureStatus = (status: number) => status === 401 || status === 403;

const normalizeBaseURL = (value: unknown) => {
  if (typeof value !== "string") return "/";
  const trimmed = value.trim();
  if (!trimmed || trimmed === "/") return "/";
  const path = trimmed.startsWith("/") ? trimmed : `/${trimmed}`;
  return path.endsWith("/") ? path : `${path}/`;
};

/** Prefixes API and event paths with the base URL injected by the WebUI server. */
export const withBasePath = (path: string) => {
  const normalizedPath = path.startsWith("/") ? path.slice(1) : path;
  return `${normalizeBaseURL(window.__UPBRR_BASE_URL__)}${normalizedPath}`;
};

const setPathCaseSensitivity = (caseInsensitive: unknown) => {
  if (typeof caseInsensitive === "boolean") caseInsensitivePaths = caseInsensitive;
};

const refreshAuthState = async (signal?: AbortSignal | null) => {
  signal?.throwIfAborted();
  if (notifiedSessionLoss === "changed") throw new SessionChangedError(sessionChangedMessage);
  if (notifiedSessionLoss === "lost" || !csrfToken) return false;
  const expectedCSRFToken = csrfToken;
  const response = await fetch(withBasePath("/api/auth/status"), {
    credentials: "include",
    // Tells a server with reverse-proxy sign-in that this is the check after a
    // rejected request: report the ended session rather than mint a new one.
    headers: { "X-Upbrr-Session-Refresh": "1" },
    signal,
  });
  const payload = await parseJSONResponse<
    Record<string, unknown> & {
      authenticated?: boolean;
      csrfToken?: string;
      caseInsensitivePaths?: boolean;
    }
  >(response);
  signal?.throwIfAborted();
  if (!response.ok) {
    throw new Error(`Authentication status refresh failed (${response.status}).`);
  }
  if (payload?.authenticated === false) return false;
  if (payload?.authenticated !== true || !payload.csrfToken) {
    throw new Error("Authentication status response is incomplete.");
  }

  if (notifiedSessionLoss === "changed") throw new SessionChangedError(sessionChangedMessage);
  if (notifiedSessionLoss === "lost") return false;
  if (csrfToken !== expectedCSRFToken) {
    throw new Error("Authentication changed during refresh.");
  }
  const nextCSRFToken = String(payload.csrfToken || "");
  if (nextCSRFToken !== expectedCSRFToken) {
    throw new SessionChangedError(sessionChangedMessage);
  }
  csrfToken = nextCSRFToken;
  setPathCaseSensitivity(payload.caseInsensitivePaths);
  recreateEventStream();
  return true;
};

const closeEventStream = () => {
  if (eventStreamReconnectTimer) {
    clearTimeout(eventStreamReconnectTimer);
    eventStreamReconnectTimer = null;
  }
  if (eventStreamController) {
    eventStreamController.abort();
    eventStreamController = null;
  }
};

const ensureEventStream = () => {
  if (
    eventStreamController ||
    !csrfToken ||
    (callbacks.size === 0 && eventConnectionCallbacks.size === 0)
  ) {
    return;
  }
  const controller = new AbortController();
  eventStreamController = controller;
  void runEventStream(controller);
};

const recreateEventStream = () => {
  closeEventStream();
  ensureEventStream();
};

const scheduleEventStreamReconnect = () => {
  if (
    !csrfToken ||
    (callbacks.size === 0 && eventConnectionCallbacks.size === 0) ||
    eventStreamReconnectTimer
  ) {
    return;
  }
  eventStreamReconnectTimer = setTimeout(() => {
    eventStreamReconnectTimer = null;
    ensureEventStream();
  }, 1000);
};

const runEventStream = async (controller: AbortController) => {
  let reconnect = true;
  try {
    const response = await fetch(withBasePath("/api/events"), {
      method: "GET",
      credentials: "include",
      headers: { "X-CSRF-Token": csrfToken },
      signal: controller.signal,
    });
    if (!response.ok) {
      if (isAuthFailureStatus(response.status)) {
        let sessionLossReason: SessionLossReason | null = null;
        try {
          reconnect = await refreshAuthState();
          if (!reconnect) sessionLossReason = "lost";
        } catch (error) {
          if (error instanceof SessionChangedError) sessionLossReason = "changed";
        }
        if (sessionLossReason) {
          reconnect = false;
          if (!controller.signal.aborted) notifySessionLoss(sessionLossReason);
        }
      }
      return;
    }
    eventConnectionCallbacks.forEach((callback) => callback());
    if (!response.body) throw new Error("Event stream response body is unavailable");
    await readEventStream(response.body, controller.signal);
  } catch (_error) {
    if (!controller.signal.aborted) scheduleEventStreamReconnect();
  } finally {
    if (eventStreamController === controller) {
      eventStreamController = null;
      if (reconnect && !controller.signal.aborted) scheduleEventStreamReconnect();
    }
  }
};

const readEventStream = async (body: ReadableStream<Uint8Array>, signal: AbortSignal) => {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  const abortRead = () => void reader.cancel();
  signal.addEventListener("abort", abortRead, { once: true });
  try {
    for (;;) {
      if (signal.aborted) break;
      const { value, done } = await reader.read();
      if (done || signal.aborted) break;
      buffer += decoder.decode(value, { stream: true });
      const parts = buffer.split(/\r?\n\r?\n/);
      buffer = parts.pop() || "";
      parts.forEach(dispatchEventBlock);
    }
  } finally {
    signal.removeEventListener("abort", abortRead);
    reader.releaseLock();
  }
};

const dispatchEventBlock = (block: string) => {
  let eventName = "message";
  const data: string[] = [];
  for (const line of block.split(/\r?\n/)) {
    if (line.startsWith("event:")) eventName = line.slice("event:".length).trim();
    else if (line.startsWith("data:")) data.push(line.slice("data:".length).trimStart());
  }
  if (!callbacks.has(eventName) || data.length === 0) return;
  const payload = JSON.parse(data.join("\n"));
  callbacks.get(eventName)?.forEach((callback) => callback(payload));
};

/** Uses one caller signal for response reads, authentication refresh and the single auth retry. */
const requestJSON = async <T>(path: string, requestInit: () => RequestInit): Promise<T> => {
  const initialRequest = requestInit();
  const signal = initialRequest.signal;
  signal?.throwIfAborted();
  let response = await fetch(withBasePath(path), initialRequest);
  let payload = await parseJSONResponse<T & { error?: string; failure?: OperationFailure }>(
    response,
  );
  signal?.throwIfAborted();
  if (!response.ok && isAuthFailureStatus(response.status)) {
    let refreshed = false;
    try {
      refreshed = await refreshAuthState(signal);
      signal?.throwIfAborted();
    } catch (error) {
      signal?.throwIfAborted();
      if (error instanceof SessionChangedError && path.startsWith("/api/app/")) {
        notifySessionLoss("changed");
      }
      throw error;
    }
    if (refreshed) {
      response = await fetch(withBasePath(path), requestInit());
      payload = await parseJSONResponse<T & { error?: string; failure?: OperationFailure }>(
        response,
      );
    } else if (path.startsWith("/api/app/")) {
      notifySessionLoss("lost");
    }
  }
  signal?.throwIfAborted();
  if (!response.ok) {
    if (payload?.failure) throw new OperationFailureError(payload.failure);
    throw new Error(String(payload?.error || response.statusText || "Request failed"));
  }
  if (payload === null) throw new Error("Request returned an empty response");
  return payload as T;
};

const postJSON = async <T>(
  path: string,
  body?: unknown,
  options: AppRequestOptions = {},
): Promise<T> => {
  const correlationID = options.correlationID?.trim() || "";
  const requestInit = (): RequestInit => ({
    method: "POST",
    credentials: "include",
    headers: {
      "Content-Type": "application/json",
      ...(csrfToken ? { "X-CSRF-Token": csrfToken } : {}),
      ...(correlationID ? { "X-Upbrr-Correlation-Id": correlationID } : {}),
    },
    body: body === undefined ? undefined : JSON.stringify(body),
    signal: options.signal,
  });
  return requestJSON<T>(path, requestInit);
};

const getJSON = async <T>(path: string, options: AppRequestOptions = {}): Promise<T> => {
  const requestInit = (): RequestInit => ({
    method: "GET",
    credentials: "include",
    headers: csrfToken ? { "X-CSRF-Token": csrfToken } : {},
    signal: options.signal,
  });
  return requestJSON<T>(path, requestInit);
};

const postForm = async <T>(
  path: string,
  body: FormData,
  options: AppRequestOptions = {},
): Promise<T> => {
  const requestInit = (): RequestInit => ({
    method: "POST",
    credentials: "include",
    headers: csrfToken ? { "X-CSRF-Token": csrfToken } : {},
    body,
    signal: options.signal,
  });
  return requestJSON<T>(path, requestInit);
};

/** Initializes cookie-bound WebUI requests and event delivery for one authenticated session. */
export const initializeWebClient = (token: string, hostCaseInsensitivePaths?: boolean) => {
  notifiedSessionLoss = null;
  csrfToken = token;
  setPathCaseSensitivity(hostCaseInsensitivePaths);
  recreateEventStream();
};

/** Updates the active session CSRF token and host path comparison semantics. */
export const updateWebCSRFToken = (token: string, hostCaseInsensitivePaths?: boolean) => {
  if (token) notifiedSessionLoss = null;
  csrfToken = token;
  setPathCaseSensitivity(hostCaseInsensitivePaths);
  recreateEventStream();
};

/** Signals whether the current Web session ended or another tab replaced it. */
export const subscribeWebSessionLoss = (callback: (reason: SessionLossReason) => void) => {
  sessionLossCallbacks.add(callback);
  return () => {
    sessionLossCallbacks.delete(callback);
  };
};

/** Reports whether the WebUI host compares filesystem paths case-insensitively. */
export const isHostPathCaseInsensitive = () => caseInsensitivePaths;

/** Subscribes to a cookie-bound WebUI server-sent event. */
export const subscribeWebEvent = (eventName: string, callback: EventCallback) => {
  const listeners = callbacks.get(eventName) ?? new Set<EventCallback>();
  listeners.add(callback);
  callbacks.set(eventName, listeners);
  ensureEventStream();
  return () => {
    listeners.delete(callback);
    if (listeners.size === 0) callbacks.delete(eventName);
    if (callbacks.size === 0 && eventConnectionCallbacks.size === 0) closeEventStream();
  };
};

/**
 * Subscribes to successful event-stream connections, including reconnects, and returns cleanup.
 * Callers must fetch current state because missed events are not replayed here.
 */
export const subscribeWebEventConnection = (callback: EventConnectionCallback) => {
  eventConnectionCallbacks.add(callback);
  ensureEventStream();
  return () => {
    eventConnectionCallbacks.delete(callback);
    if (callbacks.size === 0 && eventConnectionCallbacks.size === 0) closeEventStream();
  };
};

/** Sends one typed application operation; caller cancellation also covers auth refresh and retry. */
export const requestApp = <T>(
  method: string,
  body?: unknown,
  options: AppRequestOptions = {},
): Promise<T> => {
  if (testAppRequestHandler) {
    return testAppRequestHandler(method, body, options).then((result) => result as T);
  }
  return postJSON<T>(`/api/app/${method}`, body, options);
};

/**
 * Reads a snapshot using session cookies and the caller's abort signal.
 * Production requests retry once after a successful auth refresh and reject with structured
 * operation failures when supplied by the server; empty responses also reject.
 */
export const requestAppGet = <T>(method: string, options: AppRequestOptions = {}): Promise<T> => {
  if (testAppRequestHandler) {
    return testAppRequestHandler(method, undefined, options).then((result) => result as T);
  }
  return getJSON<T>(`/api/app/${method}`, options);
};

/** Uploads multipart application content with the same session/CSRF behavior. */
export const requestAppForm = <T>(
  method: string,
  body: FormData,
  options: AppRequestOptions = {},
): Promise<T> => {
  if (testAppRequestHandler) {
    return testAppRequestHandler(method, body, options).then((result) => result as T);
  }
  return postForm<T>(`/api/app/${method}`, body, options);
};

/** Installs a request transport for unit tests without creating runtime globals. */
export const setAppRequestHandlerForTests = (handler: AppRequestHandler | null) => {
  testAppRequestHandler = handler;
};

/** Auth operations sharing the WebUI base path, cookies, and CSRF lifecycle. */
export const authClient = {
  status: async () => {
    const response = await fetch(withBasePath("/api/auth/status"), { credentials: "include" });
    const payload = await parseJSONResponse<Record<string, unknown> & { error?: string }>(response);
    if (!response.ok) {
      throw new Error(String(payload?.error || response.statusText || "Request failed"));
    }
    return payload || {};
  },
  bootstrap: (username: string, password: string, retainLogin: boolean) =>
    postJSON("/api/auth/bootstrap", { username, password, retainLogin }),
  login: (username: string, password: string, retainLogin: boolean) =>
    postJSON("/api/auth/login", { username, password, retainLogin }),
  /** Saves the first browse policy; the server rejects later mutations. */
  saveInitialBrowsePolicy: (browseRoot: string, allowUnrestrictedBrowse: boolean) =>
    postJSON("/api/auth/browse-policy", { browseRoot, allowUnrestrictedBrowse }),
  logout: () => postJSON<{ ok: boolean; redirect?: string }>("/api/auth/logout"),
};
