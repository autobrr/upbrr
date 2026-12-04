// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import type {
  ClientTorrentGroup,
  ClientTorrentLocation,
  ClientTorrentSources,
} from "../api/generated/release-workflow";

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

/** Colors matching groups by whether their torrents can supply this source. */
function headingTone(group: ClientTorrentGroup): string {
  if (group.status !== "matched") return "";
  return group.reusable ? "text-status-success" : "text-destructive-text";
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
            className="grid gap-1"
            key={JSON.stringify([
              group.status,
              group.reusable ?? false,
              group.torrents.map((torrent) => torrent.infoHash),
            ])}
          >
            <h3 className={`font-semibold ${headingTone(group)}`}>
              {heading} ({group.torrents.length})
            </h3>
            {group.differences?.length ? (
              <ul className="ml-4 list-disc text-muted-foreground">
                {group.differences.map((size) => (
                  <li key={size.path}>
                    {size.path}: local {size.localBytes} B; torrent {size.torrentBytes} B
                    (difference {size.torrentBytes - size.localBytes} B)
                  </li>
                ))}
              </ul>
            ) : null}
            <ul className="grid gap-1">
              {group.torrents.map((torrent) => {
                const details = torrentDetails(torrent);
                return (
                  <li key={JSON.stringify([torrent.client, torrent.infoHash])}>
                    <strong>{torrent.name || torrent.infoHash}</strong> on {torrent.client}
                    {torrent.selected ? " (pinned for upload)" : ""}
                    <span className="block text-muted-foreground">
                      {torrent.savePath || "Save location unavailable"} · {torrent.infoHash}
                    </span>
                    {details ? (
                      <span className="block text-muted-foreground">{details}</span>
                    ) : null}
                    {torrent.reuseIssue ? (
                      // Preserved whitespace keeps a differing space in a quoted name visible.
                      <span className="block whitespace-pre-wrap text-muted-foreground">
                        Not reusable: {torrent.reuseIssue}
                      </span>
                    ) : null}
                  </li>
                );
              })}
            </ul>
          </section>
        );
      })}
      {sources.searchIncomplete ? <p>Some clients or torrents could not be checked.</p> : null}
    </div>
  );
}
