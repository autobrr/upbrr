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

/** Piece size in MiB and on-disk identity for one listed torrent. */
function torrentDetails(torrent: ClientTorrentLocation): string {
  const details: string[] = [];
  // Piece sizes are powers of two, so the MiB value is exact.
  if (torrent.pieceLength) details.push(`Piece ${torrent.pieceLength / 1048576} MiB`);
  if (torrent.sameFiles) details.push("Same file on disk");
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
            <h3 className="font-semibold">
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
