// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { useCallback, useEffect, useRef, useState } from "react";
import { hostBrowser as hostBrowserClient } from "../../api/app";
import type { BrowseDirectoryRequest, BrowseDirectoryResponse } from "../../types";

const browseSearchDebounceMs = 250;
const browseRequestTimeoutMs = 15_000;

/**
 * Owns a bounded BrowseDirectory request lifecycle with debouncing, cancellation,
 * stale-response rejection, manual retry, and a 15-second client deadline.
 */
export function useHostBrowseRequest() {
  const [directory, setDirectory] = useState<BrowseDirectoryResponse | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const requestRevision = useRef(0);
  const requestController = useRef<AbortController | null>(null);
  const lastRequest = useRef<BrowseDirectoryRequest | null>(null);
  const searchTimer = useRef<ReturnType<typeof setTimeout> | null>(null);

  const cancelPending = useCallback(() => {
    requestRevision.current += 1;
    requestController.current?.abort();
    if (searchTimer.current !== null) clearTimeout(searchTimer.current);
    searchTimer.current = null;
  }, []);

  const load = useCallback(
    async (request: BrowseDirectoryRequest) => {
      cancelPending();
      const revision = requestRevision.current;
      const controller = new AbortController();
      requestController.current = controller;
      lastRequest.current = request;
      // One deadline covers the response body and any authentication refresh/retry.
      const deadline = setTimeout(() => {
        if (requestRevision.current !== revision) return;
        requestRevision.current += 1;
        const timeout = new DOMException(
          "Host browser request timed out after 15 seconds. Retry, or choose another path or a narrower search.",
          "TimeoutError",
        );
        controller.abort(timeout);
        setError(timeout.message);
        setLoading(false);
      }, browseRequestTimeoutMs);
      const clearDeadline = () => clearTimeout(deadline);
      controller.signal.addEventListener("abort", clearDeadline, { once: true });
      setLoading(true);
      setError("");
      try {
        const result = await hostBrowserClient.list(request, controller.signal);
        if (requestRevision.current === revision) setDirectory(result);
      } catch (cause) {
        if (requestRevision.current === revision) {
          setError(cause instanceof Error ? cause.message : String(cause));
        }
      } finally {
        clearDeadline();
        controller.signal.removeEventListener("abort", clearDeadline);
        if (requestRevision.current === revision) setLoading(false);
      }
    },
    [cancelPending],
  );

  const schedule = useCallback(
    (request: BrowseDirectoryRequest, delayMs = browseSearchDebounceMs) => {
      cancelPending();
      setDirectory(null);
      setLoading(true);
      setError("");
      searchTimer.current = setTimeout(() => void load(request), delayMs);
    },
    [cancelPending, load],
  );

  const retry = useCallback(() => {
    if (lastRequest.current) void load(lastRequest.current);
  }, [load]);

  const clearDirectory = useCallback(() => {
    setDirectory(null);
  }, []);

  const reset = useCallback(() => {
    cancelPending();
    lastRequest.current = null;
    setDirectory(null);
    setLoading(false);
    setError("");
  }, [cancelPending]);

  useEffect(() => cancelPending, [cancelPending]);

  return {
    directory,
    loading,
    error,
    cancelPending,
    clearDirectory,
    load,
    schedule,
    retry,
    reset,
  };
}
