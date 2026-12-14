// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { pageStyle } from "../../components/ui/pageStyle";
import { useState } from "react";
import RenderedDescription from "../../components/RenderedDescription";
import { TrackerIconImage } from "../../components/ui/tracker-icon";
import type { TrackerIconCache } from "../../hooks/useTrackerIcons";
import { trackerIconFor } from "../../hooks/useTrackerIcons";
import type { DescriptionsFacet } from "../../releaseSession/types";

type Props = {
  facet: DescriptionsFacet;
  sourcePath: string;
  useFavicons?: boolean;
  faviconOnly?: boolean;
  trackerIconSrcByName?: TrackerIconCache;
  onImageOpen?: (url: string, alt: string) => void;
};

const groupLabel = (groupKey: string, trackers: readonly string[]) => {
  if (trackers.length > 0) return trackers.join(", ");
  if (groupKey === "unit3d") return "Unit3D";
  return groupKey || "Description";
};

const editorStyle =
  "min-h-[170px] w-full resize-y rounded-lg border border-border bg-card px-3 py-2 text-[0.95rem] leading-6 text-foreground";

export default function DescriptionBuilderPage(props: Props) {
  const {
    facet,
    sourcePath,
    useFavicons = true,
    faviconOnly = false,
    trackerIconSrcByName = {},
    onImageOpen,
  } = props;
  const [expandedGroups, setExpandedGroups] = useState<Record<string, boolean>>({});
  const { view } = facet;
  const groups = view.artifact?.descriptions || [];
  const builderLoading = view.status === "running";
  const builderError = view.error;
  const builderSaved = view.notice;

  return (
    <section className="flex flex-col gap-3">
      <header className="max-w-3xl">
        <p className={pageStyle.eyebrow}>Description Builder</p>
        <h1>Customize Description</h1>
        <p className={pageStyle.subtitle}>
          Edit tracker-group raw descriptions here. Tracker-specific formatting is applied from this
          builder.
        </p>
      </header>

      <section
        className={`${pageStyle.panel} flex flex-wrap items-center justify-between gap-3 py-3`}
      >
        <div className="min-w-0">
          <p className={pageStyle.label}>Source path</p>
          <p className={`${pageStyle.value} [overflow-wrap:anywhere] text-sm`}>
            {sourcePath || "No path selected"}
          </p>
        </div>
        <button
          className="ghost"
          type="button"
          onClick={() => void facet.load()}
          disabled={builderLoading || !sourcePath.trim()}
        >
          {builderLoading ? "Refreshing..." : "Refresh descriptions"}
        </button>
      </section>

      {builderError ? <p className={pageStyle.error}>{builderError}</p> : null}
      {builderSaved ? <p className="mt-[9px] text-status-success">{builderSaved}</p> : null}

      {Object.entries(view.unmatchedDrafts).map(([draftKey, draft]) => {
        const label = groupLabel(draft.groupKey, draft.trackerIds);
        return (
          <section className={`${pageStyle.panel} grid gap-3`} key={draftKey}>
            <h2>Unsaved draft for {label}</h2>
            <p className="text-muted-foreground">
              Tracker groups changed. You can copy this draft.
            </p>
            <textarea
              aria-label={`Unsaved draft for ${label}`}
              className={editorStyle}
              value={draft.raw}
              readOnly
            />
            <div>
              <button
                className="ghost"
                type="button"
                aria-label={`Discard draft for ${label}`}
                onClick={() => facet.discardDraft(draftKey)}
              >
                Discard draft
              </button>
            </div>
          </section>
        );
      })}

      {builderLoading && groups.length === 0 ? (
        <section className={pageStyle.panel}>
          <div className="mb-2 flex flex-col gap-1">
            <h2>Building Descriptions</h2>
          </div>
          <p className="text-muted-foreground">
            Preparing tracker-group descriptions and image-host adjustments...
          </p>
        </section>
      ) : groups.length === 0 ? (
        <section className={pageStyle.panel}>
          <p className="text-muted-foreground">No tracker descriptions generated yet.</p>
        </section>
      ) : (
        groups.map((group, i) => {
          const groupKey = group.groupKey;
          const reactKey = groupKey || `default-${i}`;
          const seededRaw = group.source || "";
          const raw = view.rawByGroup[groupKey] ?? seededRaw;
          const seededRendered = group.rendered || "";
          const renderedHTML = view.renderedByGroup[groupKey] ?? seededRendered;
          const expanded = expandedGroups[groupKey] ?? false;
          const trackers = (group.trackerIds || [])
            .map((tracker) => tracker.trim())
            .filter(Boolean);
          const label = groupLabel(groupKey, trackers);
          const hideTrackerNames = faviconOnly && useFavicons && trackers.length > 0;

          return (
            <section className={`${pageStyle.panel} grid gap-3`} key={reactKey}>
              <div className="mb-1 flex flex-wrap items-start justify-between gap-3">
                <div>
                  <h2>
                    <span
                      aria-label={hideTrackerNames ? label : undefined}
                      className="inline-flex flex-wrap items-center gap-1.5"
                    >
                      {trackers.map((tracker) => (
                        <TrackerIconImage
                          tracker={tracker}
                          iconSrc={trackerIconFor(trackerIconSrcByName, tracker)}
                          enabled={useFavicons}
                          key={`${groupKey}-${tracker}`}
                        />
                      ))}
                      {hideTrackerNames ? null : label}
                    </span>
                  </h2>
                  <p className="text-muted-foreground">Workflow-owned generated description.</p>
                </div>
                <button
                  className="ghost"
                  type="button"
                  aria-label={`${expanded ? "Collapse" : "Expand"} ${label}`}
                  aria-expanded={expanded}
                  onClick={() =>
                    setExpandedGroups((prev) => ({
                      ...prev,
                      [groupKey]: !expanded,
                    }))
                  }
                >
                  {expanded ? "Collapse" : "Expand"}
                </button>
              </div>

              {expanded ? (
                <>
                  <div className="flex flex-wrap items-center gap-2">
                    <button
                      className="ghost"
                      type="button"
                      aria-label={`${builderLoading ? "Working..." : "Reset group"} ${label}`}
                      onClick={() => void facet.reset(groupKey)}
                      disabled={builderLoading || !sourcePath.trim()}
                    >
                      {builderLoading ? "Working..." : "Reset group"}
                    </button>
                    <button
                      className="ghost"
                      type="button"
                      aria-label={`${builderLoading ? "Working..." : "Render"} ${label}`}
                      onClick={() => void facet.render(groupKey)}
                      disabled={builderLoading}
                    >
                      {builderLoading ? "Working..." : "Render"}
                    </button>
                    <button
                      className="primary"
                      type="button"
                      aria-label={`${builderLoading ? "Working..." : "Save group"} ${label}`}
                      onClick={() => void facet.save(groupKey)}
                      disabled={builderLoading || !sourcePath.trim()}
                    >
                      {builderLoading ? "Working..." : "Save group"}
                    </button>
                  </div>

                  <section className={pageStyle.panel}>
                    <div className="mb-2 flex flex-col gap-1">
                      <h2>Raw Description</h2>
                      <p className="text-muted-foreground">
                        This final raw description is the upload source of truth for{" "}
                        {hideTrackerNames ? "this group" : label}.
                      </p>
                    </div>
                    <textarea
                      aria-label={`Raw description for ${label}`}
                      className={editorStyle}
                      value={raw}
                      onChange={(event) => {
                        const nextValue = event.target.value;
                        facet.edit(groupKey, nextValue);
                      }}
                    />
                  </section>

                  <section className={pageStyle.panel}>
                    <div className="mb-2 flex flex-col gap-1">
                      <h2>Rendered Raw Preview</h2>
                    </div>
                    {renderedHTML ? (
                      <RenderedDescription
                        html={renderedHTML}
                        imagePreviews={group.imagePreviews}
                        onImageOpen={onImageOpen}
                      />
                    ) : (
                      <p className="text-muted-foreground">No rendered preview yet.</p>
                    )}
                  </section>
                </>
              ) : null}
            </section>
          );
        })
      )}
    </section>
  );
}
