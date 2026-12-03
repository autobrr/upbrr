// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import type { ClientTorrentGroup, ClientTorrentSources } from "../api/generated/release-workflow";

const groupHeadings: Readonly<Record<ClientTorrentGroup["status"], string>> = {
  matched: "Matches the selected files",
  mismatched: "Different file sizes",
  unavailable: "Sizes not compared",
};

/** Lists client torrents grouped by file-size agreement with the selected source, with save locations. */
export function ClientTorrentGroups({ sources }: Readonly<{ sources: ClientTorrentSources }>) {
  return (
    <div className="grid gap-3 break-words text-sm">
      {sources.groups.map((group) => (
        <section
          aria-label={groupHeadings[group.status]}
          className="grid gap-1"
          key={JSON.stringify([group.status, group.torrents.map((torrent) => torrent.infoHash)])}
        >
          <h3 className="font-semibold">
            {groupHeadings[group.status]} ({group.torrents.length})
          </h3>
          {group.differences?.length ? (
            <ul className="ml-4 list-disc text-muted-foreground">
              {group.differences.map((size) => (
                <li key={size.path}>
                  {size.path}: local {size.localBytes} B; torrent {size.torrentBytes} B (difference{" "}
                  {size.torrentBytes - size.localBytes} B)
                </li>
              ))}
            </ul>
          ) : null}
          <ul className="grid gap-1">
            {group.torrents.map((torrent) => (
              <li key={JSON.stringify([torrent.client, torrent.infoHash])}>
                <strong>{torrent.name || torrent.infoHash}</strong> on {torrent.client}
                {torrent.selected ? " (pinned for upload)" : ""}
                <span className="block text-muted-foreground">
                  {torrent.savePath || "Save location unavailable"} · {torrent.infoHash}
                </span>
              </li>
            ))}
          </ul>
        </section>
      ))}
      {sources.searchIncomplete ? <p>Some clients or torrents could not be checked.</p> : null}
    </div>
  );
}
