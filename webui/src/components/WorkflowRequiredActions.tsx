// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { useId, useState } from "react";
import {
  ClientTorrentGroups,
  parseTorrentOptionKey,
  torrentSourceKey,
} from "./ClientTorrentGroups";
import { Badge } from "./ui/badge";
import { Button } from "./ui/button";
import { pageStyle } from "./ui/pageStyle";
import { cn } from "../utils/cn";
import type {
  ClientTorrentLocation,
  RequiredAction,
  RequiredActionOption,
  WorkflowContinuation,
} from "../api/generated/release-workflow";
import type { ReleaseRoute } from "../releaseSession/types";

const actionRoutes: Readonly<Record<string, ReleaseRoute>> = {
  answer_questionnaire: "duplicates",
  confirm_rescan: "input",
  confirm_corrections: "input",
  reprepare: "input",
  select_metadata: "input",
  select_playlist: "input",
  review_comparisons: "screenshots",
};

const actionLabels: Readonly<Record<string, string>> = {
  answer_questionnaire: "Answer tracker questions",
  confirm_rescan: "Review source",
  confirm_corrections: "Review saved values",
  reprepare: "Review source",
  select_metadata: "Review metadata",
  select_playlist: "Select playlist",
  review_comparisons: "Review comparison images",
};

const actionOwnedByDupeCard = (action: RequiredAction) =>
  action.kind === "review_duplicates" ||
  (action.kind === "authorize_rules" && Boolean(action.trackerId)) ||
  (action.kind === "provide_tracker_input" && Boolean(action.trackerId));

function actionScope(action: RequiredAction): string {
  if (action.trackerId) return `Tracker: ${action.trackerId}`;
  if (action.effectKind || action.effectScopeId) {
    return [action.effectKind, action.effectScopeId].filter(Boolean).join(" · ");
  }
  return "Workflow action";
}

function selectedEffectSummary(
  selectedValue: string,
  matchedByValue: ReadonlyMap<string, ClientTorrentLocation>,
  otherOptions: readonly RequiredActionOption[],
): string {
  const matched = matchedByValue.get(selectedValue);
  if (matched) {
    const title = matched.name || matched.infoHash;
    return `Selected: ${title} on ${matched.client} — keeps the selected input, pins this torrent, and continues preparation.`;
  }
  if (selectedValue === "ignore") {
    return "Selected: creates a new torrent from the selected input without using a client torrent.";
  }
  const other = otherOptions.find((option) => option.value === selectedValue);
  if (other) {
    return `Selected: ${other.label}.`;
  }
  return "";
}

function TorrentSourceChoiceAction({
  action,
  busy,
  onSelectTorrentSource,
}: Readonly<{
  action: RequiredAction;
  busy: boolean;
  onSelectTorrentSource?: (action: RequiredAction, selection: string) => void;
}>) {
  const idPrefix = useId();
  const radioGroupName = `${idPrefix}-torrent-source`;
  const cancelHelpId = `${idPrefix}-cancel-help`;
  const [selectedValue, setSelectedValue] = useState("");

  const options = action.options ?? [];
  const torrentByKey = new Map<string, ClientTorrentLocation>();
  for (const group of action.torrentSources?.groups ?? []) {
    for (const torrent of group.torrents) {
      if (!torrent.client || !torrent.infoHash) continue;
      const key = torrentSourceKey(torrent.client, torrent.infoHash);
      if (!torrentByKey.has(key)) {
        torrentByKey.set(key, torrent);
      }
    }
  }

  const optionsByKey = new Map<string, RequiredActionOption>();
  const matchedByValue = new Map<string, ClientTorrentLocation>();
  let cancelOption: RequiredActionOption | undefined;
  const otherOptions: RequiredActionOption[] = [];

  for (const option of options) {
    if (option.value === "cancel") {
      if (!cancelOption) cancelOption = option;
      continue;
    }
    const key = parseTorrentOptionKey(option.value);
    const matched = key ? torrentByKey.get(key) : undefined;
    if (key && matched && !optionsByKey.has(key)) {
      optionsByKey.set(key, option);
      matchedByValue.set(option.value, matched);
    } else {
      otherOptions.push(option);
    }
  }

  const selectableOptions = options.filter((option) => option.value !== "cancel");
  const effectiveSelection = selectableOptions.some((option) => option.value === selectedValue)
    ? selectedValue
    : "";
  const controlsDisabled = busy || !onSelectTorrentSource;
  const selectionSummary = effectiveSelection
    ? selectedEffectSummary(effectiveSelection, matchedByValue, otherOptions)
    : selectableOptions.length > 0
      ? "Choose one offered option above, then select Continue."
      : "No continuation options were offered for this action.";

  return (
    <div className="grid gap-3">
      <fieldset className="m-0 grid gap-3 border-0 p-0">
        <legend className="sr-only">Choose how to proceed with client torrents</legend>
        {selectableOptions.length > 0 ? (
          <p className="text-xs text-muted-foreground">
            Only options with a radio button are offered for selection. Choose one option below,
            then click Continue.
          </p>
        ) : null}
        {action.torrentSources ? (
          <ClientTorrentGroups
            selection={{
              disabled: controlsDisabled,
              name: radioGroupName,
              onSelect: setSelectedValue,
              optionsByKey,
              selectedValue: effectiveSelection,
            }}
            sources={action.torrentSources}
          />
        ) : null}
        {otherOptions.length > 0 ? (
          <section
            aria-label="Other choices"
            className="grid gap-2 rounded-lg border border-border bg-card/70 p-3"
          >
            <h3 className="flex flex-wrap items-center gap-2 text-sm font-semibold text-foreground">
              <span>Other choices</span>
              <span className="rounded-full border border-border/80 bg-muted px-2 py-0.5 text-xs font-medium text-muted-foreground">
                ({otherOptions.length})
              </span>
            </h3>
            <ul className="grid gap-2">
              {otherOptions.map((option, index) => {
                const isSelected = effectiveSelection === option.value;
                const isIgnore = option.value === "ignore";
                const radioId = `${idPrefix}-other-${index}`;
                const detailsId = `${radioId}-details`;
                return (
                  <li
                    className={cn(
                      "grid gap-1.5 rounded-md border p-3 transition-colors",
                      isSelected
                        ? "border-primary bg-primary/5 ring-1 ring-primary/30"
                        : "border-border bg-card hover:border-primary/50",
                    )}
                    key={option.value}
                  >
                    <div className="flex flex-wrap items-start justify-between gap-2">
                      <div className="flex min-w-0 items-start gap-2.5">
                        <input
                          aria-describedby={detailsId}
                          checked={isSelected}
                          className="mt-0.5 shrink-0 cursor-pointer"
                          disabled={controlsDisabled}
                          id={radioId}
                          name={radioGroupName}
                          type="radio"
                          value={option.value}
                          onChange={() => setSelectedValue(option.value)}
                        />
                        <label
                          className="min-w-0 cursor-pointer break-words font-semibold text-foreground"
                          htmlFor={radioId}
                        >
                          {option.label}
                        </label>
                      </div>
                      {isIgnore ? <Badge tone="neutral">New torrent</Badge> : null}
                    </div>
                    <p className="pl-7 text-xs text-muted-foreground" id={detailsId}>
                      {isIgnore
                        ? "Creates a new torrent from the selected input without using a client torrent."
                        : "Continues preparation using this offered option."}
                    </p>
                  </li>
                );
              })}
            </ul>
          </section>
        ) : null}
      </fieldset>
      <div className="flex flex-wrap items-center justify-between gap-3 border-t border-border pt-3">
        <div className="grid min-w-0 gap-1 text-xs text-muted-foreground">
          <p className={cn(effectiveSelection ? "font-medium text-foreground" : "")}>
            {selectionSummary}
          </p>
          {cancelOption ? (
            <p id={cancelHelpId}>
              Canceling stops preparation for this release without applying a torrent choice.
            </p>
          ) : null}
        </div>
        <div className="flex shrink-0 flex-wrap items-center gap-2">
          {cancelOption ? (
            <Button
              aria-describedby={cancelHelpId}
              disabled={controlsDisabled}
              type="button"
              variant="secondary"
              onClick={() => onSelectTorrentSource?.(action, cancelOption.value)}
            >
              {cancelOption.label}
            </Button>
          ) : null}
          {selectableOptions.length > 0 ? (
            <Button
              disabled={controlsDisabled || !effectiveSelection}
              type="button"
              variant="primary"
              onClick={() => {
                if (effectiveSelection) onSelectTorrentSource?.(action, effectiveSelection);
              }}
            >
              Continue
            </Button>
          ) : null}
        </div>
      </div>
    </div>
  );
}

/** Shows pending non-dupe actions and lets users resolve confirmations or open the owning workflow step. */
export function WorkflowRequiredActions({
  continuation,
  onScreenshotsPage = false,
  deferredMediaActions,
  onConfirm,
  onSelectTorrentSource,
  torrentSourceBusy = false,
  onNavigate,
}: Readonly<{
  continuation?: WorkflowContinuation | null;
  onScreenshotsPage?: boolean;
  deferredMediaActions?: readonly RequiredAction[];
  onConfirm: (action: RequiredAction, confirmed?: boolean) => void;
  onNavigate: (route: ReleaseRoute) => void;
  onSelectTorrentSource?: (action: RequiredAction, selection: string) => void;
  torrentSourceBusy?: boolean;
}>) {
  const actions = (continuation?.requiredActions || []).filter(
    (action) =>
      action.status === "pending" &&
      !actionOwnedByDupeCard(action) &&
      !(
        (action.kind === "review_comparisons" ||
          (action.kind === "provide_tracker_input" && !action.trackerId)) &&
        deferredMediaActions?.some((mediaAction) => mediaAction.id === action.id)
      ),
  );
  if (!actions.length) return null;
  const onlyComparisonReview =
    onScreenshotsPage && actions.every((action) => action.kind === "review_comparisons");

  return (
    <section className={`${pageStyle.panel} mb-3 grid gap-3 py-3`} aria-live="polite">
      {!onlyComparisonReview && (
        <div>
          <p className={pageStyle.label}>Action required</p>
          <h2>Release workflow needs input</h2>
        </div>
      )}
      <div className="grid gap-2">
        {actions.map((action) => {
          if (onScreenshotsPage && action.kind === "review_comparisons") {
            return (
              <article
                className="rounded border border-[var(--status-warning)] bg-card p-3 text-sm"
                key={action.id}
              >
                <h2 className="font-semibold">Review required before upload</h2>
                <p>{action.prompt}</p>
              </article>
            );
          }
          const route = actionRoutes[action.kind];
          return (
            <article
              className="grid gap-2 rounded border border-[var(--status-warning)] bg-card p-3"
              key={action.id}
            >
              <div className="flex flex-wrap items-start justify-between gap-2">
                <p className="font-semibold text-foreground">{action.prompt}</p>
                <span className="text-muted-foreground text-sm">{actionScope(action)}</span>
              </div>
              <p className="text-muted-foreground text-xs">
                Action: {action.kind.replaceAll("_", " ")}
              </p>
              {action.kind === "select_torrent_source" &&
              (action.torrentSources || action.options?.length) ? (
                <TorrentSourceChoiceAction
                  action={action}
                  busy={torrentSourceBusy}
                  key={`${action.id}:${action.workflowRevision}`}
                  onSelectTorrentSource={onSelectTorrentSource}
                />
              ) : action.kind === "authorize_rules" ? (
                <div>
                  <button className="ghost" type="button" onClick={() => onConfirm(action, true)}>
                    Continue upload
                  </button>
                  {action.releaseRule === "modified_release" && (
                    <button
                      className="ghost"
                      type="button"
                      onClick={() => onConfirm(action, false)}
                    >
                      Decline upload
                    </button>
                  )}
                </div>
              ) : action.kind === "reconcile_submission" ? (
                <div>
                  <button className="ghost" type="button" onClick={() => onConfirm(action, true)}>
                    {action.options?.find((option) => option.value === "not_completed")?.label ||
                      "Confirmed not completed"}
                  </button>
                </div>
              ) : action.kind === "resolve_tracker_preparation" ? (
                <div className="flex flex-wrap gap-2">
                  <button className="ghost" type="button" onClick={() => onConfirm(action, true)}>
                    {action.options?.find((option) => option.value === "confirm")?.label ||
                      "Continue upload"}
                  </button>
                  <button className="ghost" type="button" onClick={() => onConfirm(action, false)}>
                    {action.options?.find((option) => option.value === "resolve")?.label ||
                      "Try alternative"}
                  </button>
                </div>
              ) : route ? (
                <div>
                  <button className="ghost" type="button" onClick={() => onNavigate(route)}>
                    {actionLabels[action.kind] || "Open workflow step"}
                  </button>
                </div>
              ) : (
                <p className="text-muted-foreground text-sm">
                  Continue from the relevant workflow page.
                </p>
              )}
            </article>
          );
        })}
      </div>
    </section>
  );
}
