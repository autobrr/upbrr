// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { isHostPathCaseInsensitive } from "../../api/client";
import type { BrowseDirectoryEntry } from "../../types";
import {
  filterSourcePathHistory,
  isBrowseRootSearchQuery,
  sameSourcePath,
  type SourcePathHistoryEntry,
  type SourcePathMode,
} from "../../utils/inputHistory";
import { useHostBrowseRequest } from "./useHostBrowseRequest";

type Props = Readonly<{
  value: string;
  history: readonly SourcePathHistoryEntry[];
  discHint: string;
  inputClassName: string;
  onChange: (value: string) => void;
  onSelect: (path: string, mode: SourcePathMode) => void;
  onOpenChange?: (open: boolean) => void;
}>;

type SourceOption =
  | Readonly<{ kind: "history"; path: string; mode: SourcePathMode }>
  | Readonly<{ kind: "browse"; entry: BrowseDirectoryEntry }>;

/**
 * Source path input combining remembered path history with automatic debounced
 * recursive search across authorized browse roots for both folders and video/ISO files.
 */
export function SourcePathInput({
  value,
  history,
  discHint,
  inputClassName,
  onChange,
  onSelect,
  onOpenChange,
}: Props) {
  const { directory, loading, error, schedule, retry, reset } = useHostBrowseRequest();
  const [open, setOpen] = useState(false);
  const [searchQuery, setSearchQuery] = useState("");
  const [activeIndex, setActiveIndex] = useState(-1);
  const containerRef = useRef<HTMLDivElement | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const listRef = useRef<HTMLDivElement | null>(null);

  const trimmedValue = value.trim();
  const activeSearch = Boolean(searchQuery) && trimmedValue === searchQuery;
  const caseInsensitive = isHostPathCaseInsensitive();

  const matchingHistory = useMemo(
    () =>
      activeSearch ? filterSourcePathHistory(history, searchQuery, caseInsensitive) : [...history],
    [activeSearch, caseInsensitive, history, searchQuery],
  );

  const browseMatches = useMemo(() => {
    if (!activeSearch) return [];
    return (directory?.entries ?? []).filter(
      (entry) =>
        !matchingHistory.some((item) => sameSourcePath(item.path, entry.path, caseInsensitive)),
    );
  }, [activeSearch, caseInsensitive, directory?.entries, matchingHistory]);

  const options = useMemo<SourceOption[]>(
    () => [
      ...matchingHistory.map((item) => ({
        kind: "history" as const,
        path: item.path,
        mode: item.mode,
      })),
      ...browseMatches.map((entry) => ({ kind: "browse" as const, entry })),
    ],
    [browseMatches, matchingHistory],
  );

  const dropdownOpen = open && (activeSearch || history.length > 0);
  const listboxOpen = dropdownOpen && options.length > 0;
  const activeOption =
    dropdownOpen && activeIndex >= 0 && activeIndex < options.length ? options[activeIndex] : null;
  const activeID = activeOption ? `source-path-option-${activeIndex}` : undefined;

  const closeDropdown = useCallback(() => {
    setOpen(false);
    setActiveIndex(-1);
    if (loading) {
      setSearchQuery("");
      reset();
    }
  }, [loading, reset]);

  useEffect(() => {
    onOpenChange?.(dropdownOpen);
  }, [dropdownOpen, onOpenChange]);

  useEffect(() => {
    if (!dropdownOpen) return;
    const handlePointerDown = (event: PointerEvent) => {
      const target = event.target;
      if (!(target instanceof Node) || containerRef.current?.contains(target)) {
        return;
      }
      closeDropdown();
    };
    document.addEventListener("pointerdown", handlePointerDown);
    return () => document.removeEventListener("pointerdown", handlePointerDown);
  }, [closeDropdown, dropdownOpen]);

  useEffect(() => {
    if (activeID) {
      listRef.current?.querySelector(`[id="${activeID}"]`)?.scrollIntoView({ block: "nearest" });
    }
  }, [activeID]);

  const startBrowseSearch = (query: string) => {
    setSearchQuery(query);
    setActiveIndex(-1);
    setOpen(true);
    schedule({ path: "", mode: "file", scope: "roots", query });
  };

  const openDropdown = (): boolean => {
    if (isBrowseRootSearchQuery(value, caseInsensitive)) {
      if (activeSearch && (directory || loading || error)) {
        setOpen(true);
        return true;
      }
      startBrowseSearch(trimmedValue);
      return true;
    }
    if (history.length > 0) {
      setOpen(true);
      return true;
    }
    return false;
  };

  const handleChange = (nextValue: string) => {
    onChange(nextValue);
    setActiveIndex(-1);
    if (isBrowseRootSearchQuery(nextValue, caseInsensitive)) {
      const query = nextValue.trim();
      if (query === searchQuery && !error && (loading || directory)) {
        setOpen(true);
        return;
      }
      startBrowseSearch(query);
      return;
    }
    setSearchQuery("");
    reset();
    setOpen(!nextValue.trim() && history.length > 0);
  };

  const selectOption = (option: SourceOption) => {
    inputRef.current?.focus();
    setSearchQuery("");
    reset();
    setOpen(false);
    setActiveIndex(-1);
    if (option.kind === "history") {
      onSelect(option.path, option.mode);
      return;
    }
    onSelect(option.entry.path, option.entry.isDir ? "folder" : "file");
  };

  const showHistoryHeading = activeSearch && matchingHistory.length > 0;
  const showBrowseHeading = activeSearch && matchingHistory.length > 0 && browseMatches.length > 0;
  const showEmptySearch =
    activeSearch &&
    !loading &&
    !error &&
    Boolean(directory) &&
    matchingHistory.length === 0 &&
    browseMatches.length === 0;
  const searchStatus =
    activeSearch && loading
      ? "Searching all browse roots..."
      : activeSearch && directory?.incomplete
        ? "Search results are incomplete. Narrow your search or use Browse file / Browse folder."
        : showEmptySearch
          ? "No matching paths."
          : "";

  return (
    <div
      className="grid gap-1.5 text-sm text-muted-foreground"
      ref={containerRef}
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget)) {
          closeDropdown();
        }
      }}
      onKeyDown={(event) => {
        if (event.key === "Escape" && dropdownOpen && !event.nativeEvent.isComposing) {
          event.preventDefault();
          inputRef.current?.focus();
          closeDropdown();
        }
      }}
    >
      <label htmlFor="source-path">Source path</label>
      <div className="relative">
        <input
          ref={inputRef}
          id="source-path"
          role="combobox"
          className={inputClassName}
          value={value}
          onChange={(event) => handleChange(event.target.value)}
          onFocus={openDropdown}
          onClick={openDropdown}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing) return;
            if (event.key === "ArrowDown" || event.key === "ArrowUp") {
              if (!dropdownOpen) {
                const opened = openDropdown();
                if (!opened) return;
                event.preventDefault();
                if (
                  (!isBrowseRootSearchQuery(value, caseInsensitive) || activeSearch) &&
                  options.length > 0
                ) {
                  setActiveIndex(event.key === "ArrowDown" ? 0 : options.length - 1);
                }
                return;
              }
              if (!options.length) return;
              event.preventDefault();
              setActiveIndex((previous) =>
                event.key === "ArrowDown"
                  ? Math.min(previous + 1, options.length - 1)
                  : previous <= 0
                    ? options.length - 1
                    : previous - 1,
              );
            } else if (event.key === "Enter" && activeOption) {
              event.preventDefault();
              selectOption(activeOption);
            } else if (["ArrowLeft", "ArrowRight", "Home", "End"].includes(event.key)) {
              setActiveIndex(-1);
            }
          }}
          placeholder="Search browse paths or enter a file or folder"
          autoComplete="off"
          aria-autocomplete="list"
          aria-expanded={listboxOpen}
          aria-haspopup="listbox"
          aria-controls={listboxOpen ? "source-path-history" : undefined}
          aria-activedescendant={activeID}
        />
        {dropdownOpen ? (
          <div
            tabIndex={-1}
            className="absolute top-[calc(100%+5px)] right-0 left-0 z-30 grid max-h-[320px] gap-1 overflow-auto rounded-lg border border-foreground/10 bg-card p-1.5 shadow-[var(--shadow)]"
          >
            {activeSearch && error ? (
              <div className="flex flex-wrap items-center justify-between gap-2 px-2 py-1">
                <p className="m-0 text-xs text-destructive" role="alert">
                  {error}
                </p>
                <button
                  className="ghost text-xs"
                  type="button"
                  onMouseDown={(event) => event.preventDefault()}
                  onClick={() => {
                    inputRef.current?.focus();
                    retry();
                  }}
                >
                  Retry
                </button>
              </div>
            ) : null}
            <p className="m-0 px-2 py-1 text-xs text-muted-foreground empty:hidden" role="status">
              {searchStatus}
            </p>
            {listboxOpen ? (
              <div
                ref={listRef}
                id="source-path-history"
                className="grid gap-1"
                role="listbox"
                aria-label={activeSearch ? "Matching source paths" : "Source path history"}
              >
                {showHistoryHeading ? (
                  <p
                    role="presentation"
                    className="m-0 px-2 pt-1 text-[0.72rem] font-semibold tracking-wide text-muted-foreground uppercase"
                  >
                    Recent
                  </p>
                ) : null}
                {matchingHistory.map((entry, index) => (
                  <button
                    key={`history:${entry.path}`}
                    id={`source-path-option-${index}`}
                    className={`w-full cursor-pointer rounded-md border-0 px-2 py-[7px] text-left text-foreground hover:bg-foreground/10 focus:bg-foreground/10 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring ${index === activeIndex ? "bg-foreground/10" : "bg-transparent"}`}
                    type="button"
                    tabIndex={-1}
                    role="option"
                    aria-selected={index === activeIndex}
                    onMouseDown={(event) => event.preventDefault()}
                    onClick={() => selectOption({ kind: "history", ...entry })}
                  >
                    <span className="block font-mono text-[0.95rem] [overflow-wrap:anywhere]">
                      {entry.path}
                    </span>
                  </button>
                ))}
                {showBrowseHeading ? (
                  <p
                    role="presentation"
                    className="m-0 px-2 pt-1 text-[0.72rem] font-semibold tracking-wide text-muted-foreground uppercase"
                  >
                    Browse paths
                  </p>
                ) : null}
                {browseMatches.map((entry, browseIndex) => {
                  const index = matchingHistory.length + browseIndex;
                  return (
                    <button
                      key={`browse:${entry.path}`}
                      id={`source-path-option-${index}`}
                      className={`flex w-full cursor-pointer items-start justify-between gap-2 rounded-md border-0 px-2 py-[7px] text-left text-foreground hover:bg-foreground/10 focus:bg-foreground/10 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring ${index === activeIndex ? "bg-foreground/10" : "bg-transparent"}`}
                      type="button"
                      tabIndex={-1}
                      role="option"
                      aria-selected={index === activeIndex}
                      onMouseDown={(event) => event.preventDefault()}
                      onClick={() => selectOption({ kind: "browse", entry })}
                    >
                      <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">
                        <span className="block text-sm">
                          {entry.isDir ? "[DIR] " : ""}
                          {entry.name}
                        </span>
                        <span className="block font-mono text-xs text-muted-foreground">
                          {entry.path}
                        </span>
                      </span>
                      <span className="shrink-0 text-xs whitespace-nowrap text-muted-foreground">
                        {entry.isDir
                          ? "Folder"
                          : `${Math.round(entry.size / 1024).toLocaleString()} KiB`}
                      </span>
                    </button>
                  );
                })}
              </div>
            ) : null}
          </div>
        ) : null}
      </div>
      <span className="text-xs leading-tight text-muted-foreground">
        {discHint || "File, disc folder, or Season Pack folder."}
      </span>
    </div>
  );
}
