// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initializeWebClient, setAppRequestHandlerForTests } from "../../api/client";
import type {
  BrowseDirectoryEntry,
  BrowseDirectoryRequest,
  BrowseDirectoryResponse,
} from "../../types";
import type { SourcePathHistoryEntry, SourcePathMode } from "../../utils/inputHistory";
import { SourcePathInput } from "./SourcePathInput";

const entry = (name: string, path = `/media/${name}`, isDir = true): BrowseDirectoryEntry => ({
  name,
  path,
  isDir,
  size: isDir ? 0 : 2048,
  modifiedAt: "2026-01-01T00:00:00Z",
});

const response = (
  entries: BrowseDirectoryEntry[],
  extra: Partial<BrowseDirectoryResponse> = {},
): BrowseDirectoryResponse => ({
  scope: "roots",
  currentPath: "",
  parentPath: "",
  mode: "file",
  entries,
  ...extra,
});

const deferred = () => {
  let resolve!: (value: BrowseDirectoryResponse) => void;
  let reject!: (reason: Error) => void;
  const promise = new Promise<BrowseDirectoryResponse>((yes, no) => {
    resolve = yes;
    reject = no;
  });
  return { promise, resolve, reject };
};

const flush = () => act(async () => {});
const advanceSearch = () =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(250);
  });

const installBrowser = (
  handler: (
    request: BrowseDirectoryRequest,
    signal?: AbortSignal,
  ) => Promise<BrowseDirectoryResponse>,
) => {
  const list = vi.fn(handler);
  setAppRequestHandlerForTests((method, body, options) => {
    expect(method).toBe("BrowseDirectory");
    return list(body as BrowseDirectoryRequest, options?.signal);
  });
  return list;
};

function Harness({
  initialValue = "",
  history = [],
  onSelect = vi.fn(),
  onOpenChange,
}: Readonly<{
  initialValue?: string;
  history?: readonly SourcePathHistoryEntry[];
  onSelect?: (path: string, mode: SourcePathMode) => void;
  onOpenChange?: (open: boolean) => void;
}>) {
  const [value, setValue] = useState(initialValue);
  return (
    <div>
      <SourcePathInput
        value={value}
        history={history}
        discHint=""
        inputClassName="h-8"
        onChange={setValue}
        onSelect={(path, mode) => {
          setValue(path);
          onSelect(path, mode);
        }}
        onOpenChange={onOpenChange}
      />
      <button type="button">Outside</button>
    </div>
  );
}

describe("SourcePathInput", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    initializeWebClient("csrf-token", false);
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
  });

  it("debounces automatic browse-roots searches and selects both files and folders with exact paths", async () => {
    const onSelect = vi.fn();
    const list = installBrowser(async () =>
      response([
        entry("Beacon-Voyage", "/first/nested/Beacon-Voyage", true),
        entry("Beacon_Voyage.mkv", "/second/nested/Beacon_Voyage.mkv", false),
      ]),
    );

    render(<Harness onSelect={onSelect} />);
    const input = screen.getByLabelText("Source path");

    fireEvent.change(input, { target: { value: "voyage beacon" } });
    expect(screen.getByRole("status")).toHaveTextContent("Searching all browse roots");
    expect(list).not.toHaveBeenCalled();

    await advanceSearch();
    expect(list).toHaveBeenCalledTimes(1);
    expect(list).toHaveBeenCalledWith(
      { path: "", mode: "file", scope: "roots", query: "voyage beacon" },
      expect.any(AbortSignal),
    );

    const listbox = screen.getByRole("listbox", { name: "Matching source paths" });
    expect(within(listbox).getByText("[DIR] Beacon-Voyage")).toBeVisible();
    expect(within(listbox).getByText("/first/nested/Beacon-Voyage")).toBeVisible();
    expect(within(listbox).getByText("Beacon_Voyage.mkv")).toBeVisible();
    expect(within(listbox).getByText("/second/nested/Beacon_Voyage.mkv")).toBeVisible();

    fireEvent.click(within(listbox).getByRole("option", { name: /Beacon_Voyage\.mkv/ }));
    expect(onSelect).toHaveBeenCalledWith("/second/nested/Beacon_Voyage.mkv", "file");
    expect(input).toHaveValue("/second/nested/Beacon_Voyage.mkv");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();

    // Selecting a result does not trigger another roots search.
    await advanceSearch();
    expect(list).toHaveBeenCalledTimes(1);

    // Keyboard navigation can select a folder match directly.
    fireEvent.change(input, { target: { value: "beacon" } });
    await advanceSearch();
    fireEvent.keyDown(input, { key: "Enter" });
    expect(onSelect).toHaveBeenCalledTimes(1);
    fireEvent.keyDown(input, { key: "ArrowDown" });
    fireEvent.keyDown(input, { key: "Enter" });
    expect(onSelect).toHaveBeenLastCalledWith("/first/nested/Beacon-Voyage", "folder");
    expect(input).toHaveValue("/first/nested/Beacon-Voyage");
  });

  it("does not search browse roots for empty focus, explicit host paths, or separator-only queries", async () => {
    const list = installBrowser(async () => response([]));
    const history: SourcePathHistoryEntry[] = [
      { path: "C:\\media\\Previously.Used.mkv", mode: "file" },
    ];

    render(<Harness history={history} />);
    const input = screen.getByLabelText("Source path");

    fireEvent.focus(input);
    expect(
      within(screen.getByRole("listbox", { name: "Source path history" })).getByText(
        "C:\\media\\Previously.Used.mkv",
      ),
    ).toBeVisible();

    fireEvent.change(input, { target: { value: "beacon" } });
    fireEvent.change(input, { target: { value: "C:\\media\\Other.mkv" } });
    fireEvent.change(input, { target: { value: "/mnt/media/Other.mkv" } });
    fireEvent.change(input, { target: { value: "... ---" } });
    fireEvent.change(input, { target: { value: "a".repeat(1025) } });
    await advanceSearch();

    expect(list).not.toHaveBeenCalled();
  });

  it("shows matching history immediately and deduplicates identical browse results", async () => {
    initializeWebClient("csrf-token", true);
    const pending = deferred();
    installBrowser(async () => pending.promise);

    render(
      <Harness
        history={[
          { path: "C:\\Media\\Beacon_Voyage.mkv", mode: "file" },
          { path: "C:\\Media\\Unrelated.mkv", mode: "file" },
        ]}
      />,
    );
    const input = screen.getByLabelText("Source path");
    fireEvent.change(input, { target: { value: "beacon" } });

    const listbox = screen.getByRole("listbox", { name: "Matching source paths" });
    expect(within(listbox).getAllByRole("option")).toHaveLength(1);
    expect(within(listbox).getByText("C:\\Media\\Beacon_Voyage.mkv")).toBeVisible();
    expect(within(listbox).queryByText("C:\\Media\\Unrelated.mkv")).not.toBeInTheDocument();

    await advanceSearch();
    await act(async () =>
      pending.resolve(response([entry("Beacon_Voyage.mkv", "c:/media/beacon_voyage.mkv", false)])),
    );

    expect(within(listbox).getAllByRole("option")).toHaveLength(1);
    expect(screen.queryByText("No matching paths.")).not.toBeInTheDocument();
  });

  it.each([
    {
      rememberedPath: "/media/Beacon/Voyage.mkv",
      browsePath: "/media/Beacon\\Voyage.mkv",
      name: "Beacon\\Voyage.mkv",
      mode: "file" as const,
    },
    {
      rememberedPath: "/media/Beacon",
      browsePath: "/media/Beacon ",
      name: "Beacon ",
      mode: "folder" as const,
    },
  ])(
    "keeps Unix browse result $browsePath distinct from remembered path $rememberedPath",
    async ({ rememberedPath, browsePath, name, mode }) => {
      installBrowser(async () => response([entry(name, browsePath, mode === "folder")]));
      const onSelect = vi.fn();

      render(<Harness history={[{ path: rememberedPath, mode }]} onSelect={onSelect} />);
      const input = screen.getByRole("combobox", { name: "Source path" });
      fireEvent.change(input, { target: { value: "Beacon" } });
      await advanceSearch();

      const listbox = screen.getByRole("listbox", { name: "Matching source paths" });
      const options = within(listbox).getAllByRole("option");
      expect(options).toHaveLength(2);
      expect(options[0]).toHaveTextContent(rememberedPath);
      fireEvent.click(options[1]);
      expect(onSelect).toHaveBeenCalledWith(browsePath, mode);
      expect(input).toHaveValue(browsePath);
    },
  );

  it("announces an empty search in the same status region while keeping focus in the input", async () => {
    installBrowser(async () => response([]));
    render(<Harness />);
    const input = screen.getByRole("combobox", { name: "Source path" });
    act(() => input.focus());
    fireEvent.change(input, { target: { value: "Beacon" } });

    const status = screen.getByRole("status");
    expect(status).toHaveTextContent("Searching all browse roots...");
    await advanceSearch();
    expect(status).toHaveTextContent("No matching paths.");
    expect(input).toHaveFocus();
  });

  it("ignores superseded replies, cancels on Escape or unmount, shows incomplete results, and retries errors manually", async () => {
    const first = deferred();
    const second = deferred();
    const third = deferred();
    let calls = 0;
    const list = installBrowser(async () => {
      calls += 1;
      if (calls === 1) return first.promise;
      if (calls === 2) return second.promise;
      if (calls === 3) return third.promise;
      return response([entry("Retried.mkv", "/root/Retried.mkv", false)], { incomplete: true });
    });

    const { unmount } = render(<Harness />);
    const input = screen.getByLabelText("Source path");

    fireEvent.change(input, { target: { value: "first" } });
    await advanceSearch();
    fireEvent.change(input, { target: { value: "second" } });
    await advanceSearch();

    expect(list.mock.calls[0][1]?.aborted).toBe(true);
    await act(async () => first.resolve(response([entry("Stale.mkv", "/root/Stale.mkv", false)])));
    expect(screen.queryByText("Stale.mkv")).not.toBeInTheDocument();

    await act(async () => second.reject(new Error("browse roots unavailable")));
    expect(screen.getByRole("alert")).toHaveTextContent("browse roots unavailable");
    await act(async () => vi.advanceTimersByTimeAsync(15_000));
    expect(list).toHaveBeenCalledTimes(2);

    // Retry re-runs the failed request; Escape aborts it while in flight.
    const retry = screen.getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    fireEvent.click(retry);
    await flush();
    expect(input).toHaveFocus();
    expect(list).toHaveBeenCalledTimes(3);
    expect(list).toHaveBeenLastCalledWith(
      { path: "", mode: "file", scope: "roots", query: "second" },
      expect.any(AbortSignal),
    );
    fireEvent.keyDown(input, { key: "Escape" });
    expect(list.mock.calls[2][1]?.aborted).toBe(true);
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();

    // Clicking back into the input restarts the cancelled query and renders incomplete results.
    fireEvent.click(input);
    await advanceSearch();
    expect(screen.getByRole("status")).toHaveTextContent("Search results are incomplete");
    expect(screen.getByText("Retried.mkv")).toBeVisible();

    // Unmounting while a request is in flight aborts it.
    const inflight = deferred();
    list.mockImplementationOnce(async () => inflight.promise);
    fireEvent.change(input, { target: { value: "closing" } });
    await advanceSearch();
    unmount();
    expect(list.mock.calls[4][1]?.aborted).toBe(true);
  });
});
