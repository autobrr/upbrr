// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type {
  Operation as WorkflowOperationStatus,
  RequiredAction,
  WorkflowContinuation,
} from "../api/generated/release-workflow";
import { WorkflowOperationProgress } from "./WorkflowOperationProgress";
import { WorkflowRequiredActions } from "./WorkflowRequiredActions";

afterEach(cleanup);

const action = (values: Partial<RequiredAction> = {}): RequiredAction => ({
  createdAt: "2026-07-26T00:00:00Z",
  id: "action-1",
  kind: "review_duplicates",
  prompt: "Review the duplicate match.",
  status: "pending",
  trackerId: "EXAMPLE",
  workflowRevision: 4,
  ...values,
});

const continuation = (requiredActions: readonly RequiredAction[]): WorkflowContinuation => ({
  availableGoals: [],
  disposition: "needs_action",
  lifecycle: "waiting",
  refs: {},
  requiredActions,
});

describe("WorkflowRequiredActions", () => {
  it.each([
    { kind: "answer_questionnaire", label: "Answer tracker questions", route: "duplicates" },
    { kind: "review_comparisons", label: "Review comparison images", route: "screenshots" },
  ])("routes $kind to its owner without approving it", ({ kind, label, route }) => {
    const navigate = vi.fn();
    const confirm = vi.fn();
    render(
      <WorkflowRequiredActions
        continuation={continuation([action({ kind })])}
        onConfirm={confirm}
        onNavigate={navigate}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: label }));
    expect(navigate).toHaveBeenCalledWith(route);
    expect(confirm).not.toHaveBeenCalled();
  });

  it("groups client torrents by file sizes with save locations and only offers eligible choices", () => {
    const select = vi.fn();
    const conflict = action({
      kind: "select_torrent_source",
      trackerId: undefined,
      prompt: "Client torrents disagree on file sizes.",
      options: [
        { value: "good:One", label: "Use Matching source on One" },
        { value: "ignore", label: "Use no client torrent" },
        { value: "cancel", label: "Cancel" },
      ],
      torrentSources: {
        searchIncomplete: true,
        groups: [
          {
            status: "matched",
            reusable: true,
            torrents: [
              {
                name: "Matching source",
                client: "One",
                infoHash: "good",
                savePath: "/data/a",
                reusable: true,
              },
            ],
          },
          {
            status: "mismatched",
            differences: [{ path: "Movie.mkv", localBytes: 100, torrentBytes: 125 }],
            torrents: [{ name: "Conflicting source", client: "Two", infoHash: "bad" }],
          },
        ],
      },
    });
    render(
      <WorkflowRequiredActions
        continuation={continuation([conflict])}
        onConfirm={vi.fn()}
        onNavigate={vi.fn()}
        onSelectTorrentSource={select}
      />,
    );
    const matching = screen.getByRole("region", { name: "Matches the selected files — reusable" });
    expect(within(matching).getByText(/\/data\/a/)).toBeVisible();
    const differing = screen.getByRole("region", { name: "Different file sizes" });
    expect(within(differing).getByText(/Movie.mkv: local 100 B; torrent 125 B/)).toBeVisible();
    expect(within(differing).getByText(/Save location unavailable/)).toBeVisible();
    expect(screen.getByText(/Some clients or torrents could not be checked/)).toBeVisible();
    expect(screen.queryByRole("button", { name: /Conflicting source/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Use Matching source on One" }));
    expect(select).toHaveBeenCalledWith(conflict, "good:One");
  });

  it("shows comparison review on its page without a redundant link and keeps other actions", () => {
    render(
      <WorkflowRequiredActions
        continuation={continuation([
          action({ kind: "review_comparisons" }),
          action({ id: "action-2", kind: "answer_questionnaire" }),
        ])}
        onScreenshotsPage
        onConfirm={vi.fn()}
        onNavigate={vi.fn()}
      />,
    );
    expect(screen.getByRole("heading", { name: "Review required before upload" })).toBeVisible();
    expect(screen.queryByRole("button", { name: "Review comparison images" })).toBeNull();
    expect(screen.getByRole("button", { name: "Answer tracker questions" })).toBeVisible();
  });

  it("defers media preparation on Dupe Check and still shows tracker questions and hosting reconciliation", () => {
    const images = action({
      id: "images",
      kind: "provide_tracker_input",
      trackerId: undefined,
      prompt: "Capture more release screenshots.",
    });
    const review = action({
      id: "review",
      kind: "review_comparisons",
      trackerId: undefined,
      prompt: "Review the comparisons before upload.",
    });
    const reconciliation = action({
      id: "reconcile",
      kind: "reconcile_submission",
      trackerId: undefined,
      prompt: "Verify the outcome of the image upload.",
    });
    const trackerInput = action({
      id: "tracker-input",
      kind: "provide_tracker_input",
      trackerId: undefined,
      prompt: "Provide the missing release facts.",
    });
    const props = {
      continuation: continuation([
        images,
        review,
        reconciliation,
        trackerInput,
        action({ kind: "answer_questionnaire" }),
      ]),
      onConfirm: vi.fn(),
      onNavigate: vi.fn(),
    };
    const { rerender } = render(
      <WorkflowRequiredActions
        {...props}
        deferredMediaActions={[images, review, reconciliation]}
      />,
    );
    expect(screen.queryByText(images.prompt)).not.toBeInTheDocument();
    expect(screen.queryByText(review.prompt)).not.toBeInTheDocument();
    expect(screen.getByText(reconciliation.prompt)).toBeVisible();
    expect(screen.getByText(trackerInput.prompt)).toBeVisible();
    expect(screen.getByRole("button", { name: "Answer tracker questions" })).toBeVisible();
    rerender(<WorkflowRequiredActions {...props} />);
    expect(screen.getByText(images.prompt)).toBeVisible();
    expect(screen.getByText(review.prompt)).toBeVisible();
  });

  it("keeps source evidence visible while showing Blu-ray playlist progress", () => {
    render(
      <WorkflowOperationProgress
        operation={
          {
            command: "prepare_release",
            completed: 300,
            events: [
              {
                command: "prepare_release",
                disposition: "none",
                lifecycle: "running",
                message: "PLAYLIST: 7/26",
                operationId: "operation-1",
                phase: "bdinfo",
                scope: "workflow",
                scopeId: "bdinfo",
                sequence: 1,
                severity: "info",
                state: "running",
                timestamp: "2026-07-26T00:00:00Z",
                workflowId: "workflow-1",
              },
            ],
            id: "operation-1",
            items: [
              {
                completed: 0,
                id: "source_evidence",
                kind: "preparation_phase",
                label: "Collect source evidence",
                phase: "source_evidence",
                status: "running",
                total: 1,
              },
              {
                completed: 0,
                id: "bdinfo",
                kind: "preparation_phase",
                label: "Analyze Blu-ray playlists",
                phase: "bdinfo",
                status: "running",
                total: 1200,
              },
            ],
            message: "Analyzing selected Blu-ray playlists.",
            operation: "preparation",
            progress: 25,
            revision: 1,
            sequence: 1,
            startedAt: "2026-07-26T00:00:00Z",
            status: "running",
            total: 1200,
            updatedAt: "2026-07-26T00:00:00Z",
            workflowId: "workflow-1",
          } as WorkflowOperationStatus
        }
      />,
    );

    expect(screen.getByText("Collect source evidence")).toBeInTheDocument();
    expect(screen.getByText("Analyze Blu-ray playlists")).toBeInTheDocument();
    expect(screen.getByText("PLAYLIST: 7/26")).toBeInTheDocument();
  });

  it("stays visible after operation progress is complete and routes non-dupe actions", () => {
    const navigate = vi.fn();
    const completed = {
      command: "upload-media-images",
      completed: 1,
      id: "operation-1",
      progress: 100,
      status: "completed",
      total: 1,
    } as WorkflowOperationStatus;

    render(
      <>
        <WorkflowOperationProgress operation={completed} />
        <WorkflowRequiredActions
          continuation={continuation([
            action({
              kind: "select_metadata",
              prompt: "Review release metadata.",
              trackerId: undefined,
            }),
          ])}
          onConfirm={vi.fn()}
          onNavigate={navigate}
        />
      </>,
    );

    expect(screen.queryByText("upload-media-images")).not.toBeInTheDocument();
    expect(screen.getByText("Review release metadata.")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Review metadata" }));
    expect(navigate).toHaveBeenCalledWith("input");
  });

  it("routes saved correction review directly to Input", () => {
    const navigate = vi.fn();
    render(
      <WorkflowRequiredActions
        continuation={continuation([action({ kind: "confirm_corrections", trackerId: undefined })])}
        onConfirm={vi.fn()}
        onNavigate={navigate}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Review saved values" }));
    expect(navigate).toHaveBeenCalledWith("input");
    expect(screen.queryByText("Continue from the relevant workflow page.")).not.toBeInTheDocument();
  });

  it("renders unsupported actions without inventing navigation", () => {
    const navigate = vi.fn();
    const { rerender } = render(
      <WorkflowRequiredActions
        continuation={continuation([
          action({
            id: "action-unsupported",
            kind: "authenticate_tracker",
            prompt: "Authenticate the tracker.",
            trackerId: undefined,
          }),
        ])}
        onConfirm={vi.fn()}
        onNavigate={navigate}
      />,
    );

    expect(screen.getByText("Authenticate the tracker.")).toBeInTheDocument();
    expect(screen.getByText("Continue from the relevant workflow page.")).toBeInTheDocument();
    expect(screen.queryByRole("button")).not.toBeInTheDocument();

    rerender(
      <WorkflowRequiredActions
        continuation={continuation([action({ status: "resolved" })])}
        onConfirm={vi.fn()}
        onNavigate={navigate}
      />,
    );
    expect(screen.queryByText("Action required")).not.toBeInTheDocument();
  });

  it("submits the exact legacy reconciliation choice", () => {
    const confirm = vi.fn();
    const recovery = action({
      kind: "reconcile_submission",
      prompt: "Verify whether the interrupted upload completed.",
      options: [
        {
          value: "not_completed",
          label: "Confirmed not completed; allow a fresh exact attempt",
        },
      ],
    });
    render(
      <WorkflowRequiredActions
        continuation={continuation([recovery])}
        onConfirm={confirm}
        onNavigate={vi.fn()}
      />,
    );

    fireEvent.click(
      screen.getByRole("button", {
        name: "Confirmed not completed; allow a fresh exact attempt",
      }),
    );
    expect(confirm).toHaveBeenCalledWith(recovery, true);
  });

  it("leaves duplicate review and tracker naming inside dupe tracker cards", () => {
    const navigate = vi.fn();
    render(
      <WorkflowRequiredActions
        continuation={continuation([
          action(),
          action({
            id: "action-2",
            kind: "provide_tracker_input",
            prompt: "Confirm the tracker release name.",
          }),
          action({
            id: "action-3",
            kind: "authorize_rules",
            prompt: "Review the tracker rule warning.",
          }),
        ])}
        onConfirm={vi.fn()}
        onNavigate={navigate}
      />,
    );

    expect(screen.queryByText("Review the duplicate match.")).not.toBeInTheDocument();
    expect(screen.queryByText("Confirm the tracker release name.")).not.toBeInTheDocument();
    expect(screen.queryByText("Review the tracker rule warning.")).not.toBeInTheDocument();
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    expect(navigate).not.toHaveBeenCalled();
  });

  it("confirms rule authorization in place", () => {
    const confirm = vi.fn();
    render(
      <WorkflowRequiredActions
        continuation={continuation([
          action({
            kind: "authorize_rules",
            prompt: "BTN autofill returned a different series. Continue?",
            trackerId: undefined,
          }),
        ])}
        onConfirm={confirm}
        onNavigate={vi.fn()}
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: "Continue upload" }));
    expect(confirm).toHaveBeenCalledWith(
      expect.objectContaining({ kind: "authorize_rules" }),
      true,
    );
  });

  it("offers one shared modified-release yes/no decision", () => {
    const confirm = vi.fn();
    const shared = action({
      kind: "authorize_rules",
      trackerId: undefined,
      releaseRule: "modified_release",
      prompt: "Verify source provenance for all selected trackers?",
    });
    render(
      <WorkflowRequiredActions
        continuation={continuation([shared])}
        onConfirm={confirm}
        onNavigate={vi.fn()}
      />,
    );
    expect(screen.getAllByRole("button")).toHaveLength(2);
    fireEvent.click(screen.getByRole("button", { name: "Decline upload" }));
    expect(confirm).toHaveBeenCalledWith(shared, false);
    fireEvent.click(screen.getByRole("button", { name: "Continue upload" }));
    expect(confirm).toHaveBeenLastCalledWith(shared, true);
  });

  it("offers both tracker preparation decisions", () => {
    const confirm = vi.fn();
    render(
      <WorkflowRequiredActions
        continuation={continuation([
          action({
            kind: "resolve_tracker_preparation",
            prompt: "BTN autofill mismatched.",
            options: [
              { value: "confirm", label: "Continue upload" },
              { value: "resolve", label: "Try release-name autofill" },
            ],
          }),
        ])}
        onConfirm={confirm}
        onNavigate={vi.fn()}
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: "Try release-name autofill" }));
    expect(confirm).toHaveBeenCalledWith(
      expect.objectContaining({ kind: "resolve_tracker_preparation" }),
      false,
    );
  });
});
