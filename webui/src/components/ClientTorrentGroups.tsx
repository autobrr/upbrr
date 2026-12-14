// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import type {
  ClientTorrentGroup,
  ClientTorrentLocation,
  ClientTorrentSources,
} from "../api/generated/release-workflow";
import { cn } from "../utils/cn";
import { Badge } from "./ui/badge";

function groupHeading(group: ClientTorrentGroup): string {
  switch (group.status) {
    case "matched":
      return group.reusable
        ? "Matches the selected files — reusable"
        : "Matches the selected files — not reusable";
    case "mismatched":
      return "Different file sizes";
    case "unavailable":
      return "Sizes not compared";
  }
}

const dataLinkLabels: Readonly<Record<NonNullable<ClientTorrentLocation["dataLink"]>, string>> = {
  same_path: "Same path as the selected source",
  hardlink: "Hardlink of the selected source",
  symlink: "Symlink to the selected source",
  mixed: "Hardlinks and symlinks to the selected source",
};

/** Colors matching and differing groups by their agreement and reusability. */
function headingTone(group: ClientTorrentGroup): string {
  if (group.status === "matched") {
    return group.reusable ? "text-status-success" : "text-destructive-text";
  }
  if (group.status === "mismatched") return "text-status-warning";
  return "text-foreground";
}

function groupBorderTone(group: ClientTorrentGroup): string {
  if (group.status === "matched") {
    return group.reusable ? "border-[var(--status-success)]/40" : "border-destructive/40";
  }
  if (group.status === "mismatched") return "border-[var(--status-warning)]/50";
  return "border-border";
}

/** Piece size in MiB and how the torrent's data on disk relates to the selected source. */
function torrentDetails(torrent: ClientTorrentLocation): string {
  const details: string[] = [];
  // Piece sizes are powers of two, so the MiB value is exact.
  if (torrent.pieceLength) details.push(`Piece ${torrent.pieceLength / 1048576} MiB`);
  if (torrent.dataLink) details.push(dataLinkLabels[torrent.dataLink]);
  return details.join(" · ");
}

/** Lists client torrents grouped by file-size agreement and reusability, with save locations. */
export function ClientTorrentGroups({ sources }: Readonly<{ sources: ClientTorrentSources }>) {
  return (
    <div className="grid gap-3 break-words text-sm">
      {sources.groups.map((group) => {
        const heading = groupHeading(group);
        return (
          <section
            aria-label={heading}
            className={cn("grid gap-2.5 rounded-lg border bg-card/70 p-3", groupBorderTone(group))}
            key={JSON.stringify([
              group.status,
              group.reusable ?? false,
              group.differences ?? [],
              group.torrents.map((torrent) => [torrent.client, torrent.infoHash]),
            ])}
          >
            <div className="grid gap-1">
              <h3
                className={cn(
                  "flex flex-wrap items-center gap-2 text-sm font-semibold",
                  headingTone(group),
                )}
              >
                <span>{heading}</span>
                <span className="rounded-full border border-border/80 bg-muted px-2 py-0.5 text-xs font-medium text-muted-foreground">
                  ({group.torrents.length})
                </span>
              </h3>
            </div>
            {group.differences?.length ? (
              <div className="grid gap-1.5 rounded-md border border-border/80 bg-muted/40 px-3 py-2 text-xs">
                <p className="font-medium text-foreground">
                  File size differences ({group.differences.length})
                </p>
                <ul className="grid gap-1 font-mono text-muted-foreground">
                  {group.differences.map((size) => {
                    const delta = size.torrentBytes - size.localBytes;
                    return (
                      <li className="break-all text-foreground" key={size.path}>
                        {size.path}: local {size.localBytes} B; torrent {size.torrentBytes} B
                        (difference {delta > 0 ? `+${delta}` : delta} B)
                      </li>
                    );
                  })}
                </ul>
              </div>
            ) : null}
            <ul className="grid gap-2">
              {group.torrents.map((torrent) => {
                const details = torrentDetails(torrent);
                const title = torrent.name || torrent.infoHash;

                return (
                  <li
                    className="grid gap-2 rounded-md border border-border/80 bg-card p-3"
                    key={JSON.stringify([torrent.client, torrent.infoHash])}
                  >
                    <div className="flex flex-wrap items-start justify-between gap-2">
                      <div className="min-w-0 font-semibold text-foreground">
                        <span className="break-words">{title}</span>
                        <span className="font-normal text-muted-foreground">
                          {" "}
                          on {torrent.client}
                        </span>
                      </div>
                      {torrent.selected ? <Badge tone="info">pinned for upload</Badge> : null}
                    </div>
                    <div className="grid gap-1.5">
                      <dl className="grid gap-x-3 gap-y-1 text-xs sm:grid-cols-[auto_minmax(0,1fr)]">
                        <dt className="font-medium text-muted-foreground">Save path</dt>
                        <dd
                          className={cn(
                            "min-w-0 break-all",
                            torrent.savePath
                              ? "font-mono text-foreground"
                              : "text-muted-foreground",
                          )}
                        >
                          {torrent.savePath || "Save location unavailable"}
                        </dd>
                        <dt className="font-medium text-muted-foreground">Info hash</dt>
                        <dd className="min-w-0 break-all font-mono text-muted-foreground">
                          {torrent.infoHash}
                        </dd>
                        {details ? (
                          <>
                            <dt className="font-medium text-muted-foreground">Details</dt>
                            <dd className="min-w-0 text-muted-foreground">{details}</dd>
                          </>
                        ) : null}
                      </dl>
                      {torrent.reuseIssue ? (
                        // Preserved whitespace keeps a differing space in a quoted name visible.
                        <p className="whitespace-pre-wrap rounded border border-destructive/25 bg-destructive/5 px-2.5 py-1.5 text-xs text-destructive-text">
                          Not reusable: {torrent.reuseIssue}
                        </p>
                      ) : null}
                    </div>
                  </li>
                );
              })}
            </ul>
          </section>
        );
      })}
      {sources.searchIncomplete ? (
        <p
          className="rounded-md border border-[var(--status-warning)]/60 bg-[var(--status-warning)]/10 px-3 py-2 text-xs text-foreground"
          role="status"
        >
          Some clients or torrents could not be checked.
        </p>
      ) : null}
    </div>
  );
}
