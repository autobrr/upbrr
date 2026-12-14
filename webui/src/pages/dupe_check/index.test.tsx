// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { WorkflowOperationProgress } from "../../components/WorkflowOperationProgress";
import type { DuplicatesFacet } from "../../releaseSession/types";
import type { Operation as WorkflowOperationStatus } from "../../api/generated/release-workflow";
import DupeCheckPage from ".";

afterEach(cleanup);

const facetFor = (
  view: Partial<DuplicatesFacet["view"]> = {},
  commands: Partial<Omit<DuplicatesFacet, "view">> = {},
): DuplicatesFacet => ({
  view: {
    status: "idle",
    assessment: null,
    projections: null,
    preflight: null,
    completed: 0,
    total: 0,
    selectedTrackers: ["EXAMPLE"],
    releaseNameOverrides: {},
    questionnaires: [],
    preparationQuestionnaires: [],
    questionnaireStatus: "ready",
    questionnaireError: "",
    questionnaireAnswers: {},
    questionnaireDirty: false,
    error: "",
    ...view,
  },
  refreshQuestionnaires: vi.fn(async () => true),
  run: vi.fn(async () => true),
  cancel: vi.fn(async () => true),
  chooseTrackers: vi.fn(),
  confirmReleaseName: vi.fn(),
  acknowledgeReleaseName: vi.fn(async () => true),
  acknowledgeRules: vi.fn(async () => true),
  setIgnored: vi.fn(),
  answerQuestionnaire: vi.fn(),
  applyQuestionnaireAnswers: vi.fn(async () => true),
  ...commands,
});

const renderPage = (facet: DuplicatesFacet, trackers = ["EXAMPLE"]) =>
  render(
    <DupeCheckPage
      facet={facet}
      sourcePath="C:\\media\\Example"
      trackerUploadItems={trackers.map((name) => ({ name, config: {} }))}
      trackerIconSrcByName={{}}
      submissionExclusions={[]}
      workflowComplete={false}
    />,
  );

describe("DupeCheckPage", () => {
  it.each([
    {
      name: "pending after reproject",
      debug: false,
      requiresStaffToken: true,
      decision: "pending",
      confirmed: false,
      checked: false,
    },
    {
      name: "ignored without confirmation",
      requiresStaffToken: true,
      decision: "ignored",
      confirmed: false,
      checked: false,
    },
    {
      name: "confirmed current assessment",
      requiresStaffToken: true,
      decision: "ignored",
      confirmed: true,
      checked: true,
    },
    {
      name: "ordinary acknowledgement retained by current assessment",
      requiresStaffToken: false,
      decision: "ignored",
      confirmed: false,
      checked: true,
    },
    {
      name: "ordinary acknowledgement withdrawn by current assessment",
      requiresStaffToken: false,
      decision: "pending",
      confirmed: false,
      checked: false,
    },
    {
      name: "debug choice without staff attestation",
      debug: true,
      requiresStaffToken: true,
      decision: "ignored",
      confirmed: false,
      checked: true,
    },
    {
      name: "debug declined choice",
      debug: true,
      requiresStaffToken: true,
      decision: "accepted",
      confirmed: false,
      checked: false,
    },
  ])(
    "uses current assessment authority for $name",
    ({ requiresStaffToken, decision, confirmed, checked, debug }) => {
      const setIgnored = vi.fn();
      renderPage(
        facetFor(
          {
            status: "ready",
            assessment: {
              results: [
                {
                  trackerId: "EXAMPLE",
                  requiresStaffToken,
                  staffTokenConfirmed: confirmed,
                  decision,
                  status: "blocked",
                  search: { complete: true, pages: 1, candidateCount: 1 },
                  matches: [
                    { id: "remote", name: "Example.Release.2026.1080p-GRP", relation: "same_slot" },
                  ],
                },
              ],
            } as unknown as NonNullable<DuplicatesFacet["view"]["assessment"]>,
            projections: {
              executionMode: debug ? "debug" : "normal",
              projections: [{ trackerId: "EXAMPLE", readiness: "ready" }],
            } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
            preflight: {
              results: [{ trackerId: "EXAMPLE", state: "ready" }],
            } as unknown as NonNullable<DuplicatesFacet["view"]["preflight"]>,
          },
          { setIgnored },
        ),
      );
      const control = screen.getByRole("switch", {
        name: debug
          ? "Ignore duplicate evidence for EXAMPLE (debug only)"
          : requiresStaffToken
            ? "Confirm staff-issued token for EXAMPLE"
            : decision === "pending"
              ? "Acknowledge dupe risk for EXAMPLE"
              : "Ignore dupes for EXAMPLE",
      });
      expect(control).toHaveAttribute("aria-checked", String(checked));
      fireEvent.click(control);
      expect(setIgnored).toHaveBeenCalledWith("EXAMPLE", !checked);
    },
  );

  it("follows renewed backend review across refresh and repeated acknowledgements", () => {
    const setIgnored = vi.fn();
    const snapshot = (decision: string) => (
      <DupeCheckPage
        facet={facetFor(
          {
            status: "ready",
            projections: {
              projections: [{ trackerId: "EXAMPLE", readiness: "ready" }],
            } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
            preflight: {
              results: [{ trackerId: "EXAMPLE", state: "ready" }],
            } as unknown as NonNullable<DuplicatesFacet["view"]["preflight"]>,
            assessment: {
              results: [
                {
                  trackerId: "EXAMPLE",
                  decision,
                  reviewReasons: [
                    { code: "incomplete_search", message: "Search evidence requires review." },
                  ],
                  status: decision === "pending" ? "blocked" : "completed",
                  search: { complete: false, pages: 1, candidateCount: 0 },
                  matches: [],
                },
              ],
            } as unknown as NonNullable<DuplicatesFacet["view"]["assessment"]>,
          },
          { setIgnored },
        )}
        sourcePath="C:\\media\\Example"
        trackerUploadItems={[{ name: "EXAMPLE", config: {} }]}
        trackerIconSrcByName={{}}
        submissionExclusions={[]}
        workflowComplete={false}
      />
    );
    const view = render(snapshot("ignored"));
    const control = () => screen.getByRole("switch", { name: "Acknowledge dupe risk for EXAMPLE" });
    expect(control()).toHaveAttribute("aria-checked", "true");
    view.rerender(snapshot("ignored"));
    expect(control()).toHaveAttribute("aria-checked", "true");
    view.rerender(snapshot("pending"));
    expect(control()).toHaveAttribute("aria-checked", "false");
    fireEvent.click(control());
    expect(setIgnored).toHaveBeenLastCalledWith("EXAMPLE", true);
    // A failed acknowledgement must not create local authority over the pending result.
    view.rerender(snapshot("pending"));
    expect(control()).toHaveAttribute("aria-checked", "false");
    view.rerender(snapshot("ignored"));
    expect(control()).toHaveAttribute("aria-checked", "true");
    view.unmount();
    render(snapshot("pending"));
    expect(control()).toHaveAttribute("aria-checked", "false");
  });

  it.each([
    { required: true, value: "", draft: undefined, label: "Required answers missing" },
    { required: true, value: "Known", draft: undefined, label: "Required fields filled" },
    { required: true, value: "Known", draft: " ", label: "Required answers missing" },
    { required: true, value: "", draft: "Choice", label: "Required fields filled" },
    { required: false, value: "", draft: undefined, label: "Optional controls" },
  ])("describes effective questionnaire values as $label", ({ required, value, draft, label }) => {
    renderPage(
      facetFor({
        questionnaires: [
          {
            trackerId: "EXAMPLE",
            displayName: "Example Tracker",
            questionnaire: [{ key: "choice", label: "Choice", required, value }],
            questionnaireAnswers: { choice: value },
          },
        ],
        questionnaireAnswers: draft === undefined ? {} : { EXAMPLE: { choice: draft } },
      }),
    );
    const summary = screen.getByText(/Example Tracker/, { selector: "summary" });
    expect(summary).toHaveTextContent(label);
    if (draft !== undefined) expect(summary).toHaveTextContent("Unapplied changes");
  });

  it("shows the backend pack warning beside its risk acknowledgement", () => {
    const warning =
      "Audio-language matching is unverified. You may acknowledge this warning and continue the upload; this does not establish matching content or trump eligibility.";
    const setIgnored = vi.fn();
    renderPage(
      facetFor(
        {
          selectedTrackers: ["SP"],
          status: "ready",
          assessment: {
            results: [
              {
                trackerId: "SP",
                decision: "pending",
                status: "blocked",
                search: { complete: true, pages: 1, candidateCount: 1 },
                matches: [
                  {
                    id: "episode",
                    evidenceFingerprint: "synthetic-current-candidate",
                    name: "Example.Show.S01E02.1080p.WEB-DL-GRP",
                    relation: "manual_review",
                    reasons: [{ code: "pack_audio_languages_unverified", message: warning }],
                    pack: false,
                    internal: false,
                    trumpable: false,
                  },
                ],
              },
            ],
          } as unknown as NonNullable<DuplicatesFacet["view"]["assessment"]>,
          projections: {
            projections: [{ trackerId: "SP", displayName: "SP", readiness: "ready" }],
          } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
          preflight: { results: [{ trackerId: "SP", state: "ready" }] } as unknown as NonNullable<
            DuplicatesFacet["view"]["preflight"]
          >,
        },
        { setIgnored },
      ),
      ["SP"],
    );
    expect(screen.getByText(warning)).toBeInTheDocument();
    expect(
      screen.queryByText("Evidence reference: episode / synthetic-current-candidate"),
    ).not.toBeInTheDocument();
    expect(screen.getByText("manual review")).toBeInTheDocument();
    expect(screen.queryByText("proposed trumps")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("switch", { name: "Acknowledge dupe risk for SP" }));
    expect(setIgnored).toHaveBeenCalledWith("SP", true);
  });

  it.each(["pending", "ignored"])(
    "shows target policy review without candidates (%s)",
    (decision) => {
      const setIgnored = vi.fn();
      renderPage(
        facetFor(
          {
            status: "ready",
            assessment: {
              results: [
                {
                  trackerId: "EXAMPLE",
                  decision,
                  status: "blocked",
                  search: { complete: true, pages: 1, candidateCount: 0 },
                  reviewReasons: [{ code: "source_review", message: "Verify source eligibility." }],
                },
              ],
            } as unknown as NonNullable<DuplicatesFacet["view"]["assessment"]>,
            projections: {
              projections: [{ trackerId: "EXAMPLE", readiness: "ready" }],
            } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
          },
          { setIgnored },
        ),
      );
      expect(screen.getByText("Verify source eligibility.")).toBeInTheDocument();
      expect(screen.queryByLabelText("Potential duplicates")).not.toBeInTheDocument();
      const control = screen.getByRole("switch", {
        name: "Acknowledge dupe risk for EXAMPLE",
      });
      expect(control).toHaveAttribute("aria-checked", String(decision === "ignored"));
      fireEvent.click(control);
      expect(setIgnored).toHaveBeenCalledWith("EXAMPLE", decision !== "ignored");
    },
  );

  it("loads questions for initially selected trackers and starts their disclosures closed", () => {
    const facet = facetFor({
      questionnaires: [
        {
          trackerId: "EXAMPLE",
          displayName: "Example Tracker",
          questionnaire: [{ key: "choice", label: "Choice", required: true }],
        },
      ],
    });
    renderPage(facet);
    const summary = screen.getByText(/Example Tracker/, { selector: "summary" });
    expect(summary.parentElement?.tagName).toBe("DETAILS");
    expect(summary.parentElement).not.toHaveAttribute("open");
    expect(summary).toHaveTextContent("Required");
  });

  it("keeps contextual preparation details separate and disclosures open across answer updates", () => {
    const projection = {
      trackerId: "EXAMPLE",
      displayName: "Example Tracker",
      questionnaire: [
        {
          key: "choice",
          label: "Choice",
          required: true,
          options: ["First", "Second"],
          value: "First",
        },
      ],
      questionnaireAnswers: { choice: "First" },
    };
    const facet = facetFor({
      questionnaires: [projection],
      preparationQuestionnaires: [
        {
          trackerId: "EXAMPLE",
          displayName: "Example Tracker",
          questionnaire: [{ key: "poster", label: "Poster", required: true, value: "" }],
        },
      ],
    });
    const rendered = renderPage(facet);
    const questions = screen.getByRole("region", { name: "Tracker questions" });
    const preparation = screen.getByRole("region", { name: "Tracker preparation details" });
    expect(within(questions).queryByLabelText("Poster *")).not.toBeInTheDocument();
    expect(within(preparation).getByLabelText("Poster *")).toBeInTheDocument();
    const summary = within(questions).getByText(/Example Tracker/, { selector: "summary" });
    fireEvent.click(summary);
    const details = summary.parentElement;
    expect(details).toHaveAttribute("open");
    rendered.rerender(
      <DupeCheckPage
        facet={facetFor({
          ...facet.view,
          questionnaireDirty: true,
          questionnaireAnswers: { EXAMPLE: { choice: "Second" } },
        })}
        sourcePath="C:\\media\\Example"
        trackerUploadItems={[{ name: "EXAMPLE", config: {} }]}
        trackerIconSrcByName={{}}
        submissionExclusions={[]}
        workflowComplete={false}
      />,
    );
    expect(
      within(questions).getByText(/Example Tracker/, { selector: "summary" }).parentElement,
    ).toBe(details);
    expect(details).toHaveAttribute("open");
    expect(summary).toHaveTextContent("Unapplied changes");
    expect(within(questions).getByRole("combobox", { name: "Choice *" })).toHaveValue("Second");
    expect(screen.getAllByRole("button", { name: "Apply tracker answers" })).toHaveLength(1);
  });

  it("shows a fresh local draft even when it matches a rejected accepted answer", () => {
    renderPage(
      facetFor({
        preparationQuestionnaires: [
          {
            trackerId: "EXAMPLE",
            displayName: "Example Tracker",
            questionnaire: [{ key: "channel", label: "Channel", required: true, value: "" }],
            questionnaireAnswers: { channel: "rejected" },
          },
        ],
        questionnaireAnswers: { EXAMPLE: { channel: "rejected" } },
      }),
    );
    fireEvent.click(screen.getByText(/Example Tracker/, { selector: "summary" }));
    expect(screen.getByRole("textbox", { name: "Channel *" })).toHaveValue("rejected");
  });

  it("renders selected tracker multiline questions and locks review while applying", () => {
    const facet = facetFor({
      status: "running",
      questionnaireDirty: true,
      questionnaires: [
        {
          trackerId: "EXAMPLE",
          displayName: "Example Tracker",
          questionnaire: [
            {
              key: "overview",
              label: "Overview",
              kind: "textarea",
              required: true,
              help: "Describe this release",
            },
            {
              key: "choices",
              label: "Choices",
              kind: "multiselect",
              required: false,
              options: ["First"],
              help: "Choose matching values",
            },
          ],
        },
        {
          trackerId: "OTHER",
          displayName: "Other Tracker",
          questionnaire: [{ key: "other", label: "Other question", required: true }],
        },
      ],
      questionnaireAnswers: { EXAMPLE: { overview: "A retained answer" } },
    });
    renderPage(facet);
    fireEvent.click(screen.getByText(/Example Tracker/, { selector: "summary" }));
    const overview = screen.getByRole("textbox", { name: /Overview/ });
    expect(overview.tagName).toBe("TEXTAREA");
    expect(overview).toHaveValue("A retained answer");
    expect(overview).toHaveAccessibleName("Overview *");
    expect(overview).toHaveAccessibleDescription("Describe this release");
    expect(overview).toBeDisabled();
    expect(screen.getByRole("checkbox", { name: "First" })).toBeDisabled();
    expect(screen.getByRole("group", { name: "Choices" })).toHaveAccessibleDescription(
      "Choose matching values",
    );
    expect(screen.getByRole("button", { name: "Apply tracker answers" })).toBeDisabled();
    expect(screen.queryByLabelText("Other question *")).not.toBeInTheDocument();
    expect(screen.getByText("Describe this release")).toBeInTheDocument();
  });

  it("collects questionnaire answers from current workflow projections", () => {
    const answerQuestionnaire = vi.fn();
    const projections = {
      projections: [
        {
          trackerId: "EXAMPLE",
          displayName: "Example Tracker",
          questionnaire: [
            {
              key: "edition",
              label: "Edition",
              options: ["Standard", "Extended"],
              required: true,
              help: "Select the matching edition",
            },
            { key: "note", label: "Note", required: false, help: "Explain the correction" },
          ],
        },
      ],
    } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>;
    renderPage(
      facetFor({ projections, questionnaires: projections.projections }, { answerQuestionnaire }),
    );

    fireEvent.click(screen.getByText(/Example Tracker/, { selector: "summary" }));
    const edition = screen.getByRole("combobox", { name: /Edition/ });
    const note = screen.getByRole("textbox", { name: /Note/ });
    expect(edition).toHaveAccessibleName("Edition *");
    expect(note).toHaveAccessibleName("Note");
    expect(edition).toHaveAccessibleDescription("Select the matching edition");
    expect(note).toHaveAccessibleDescription("Explain the correction");
    fireEvent.change(edition, { target: { value: "Extended" } });
    fireEvent.change(note, { target: { value: "Synthetic note" } });
    expect(answerQuestionnaire).toHaveBeenCalledWith("EXAMPLE", "edition", "Extended");
    expect(answerQuestionnaire).toHaveBeenCalledWith("EXAMPLE", "note", "Synthetic note");
  });

  it("renders backend multiselect choices and applies them without uploading", () => {
    const answerQuestionnaire = vi.fn();
    const applyQuestionnaireAnswers = vi.fn(async () => true);
    const projections = {
      projections: [
        {
          trackerId: "EXAMPLE",
          displayName: "Example Tracker",
          questionnaire: [
            {
              key: "choices",
              label: "Subtitle choices",
              kind: "multiselect",
              required: true,
              options: ["Full", "Forced"],
              value: "Full",
            },
          ],
        },
      ],
    } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>;
    const facet = facetFor(
      { projections, questionnaires: projections.projections },
      { answerQuestionnaire, applyQuestionnaireAnswers },
    );
    renderPage(facet);
    fireEvent.click(screen.getByText(/Example Tracker/, { selector: "summary" }));
    expect(screen.getByRole("checkbox", { name: "Full" })).toBeChecked();
    fireEvent.click(screen.getByRole("checkbox", { name: "Forced" }));
    expect(answerQuestionnaire).toHaveBeenCalledWith("EXAMPLE", "choices", "Full,Forced");
    fireEvent.click(screen.getByRole("button", { name: "Apply tracker answers" }));
    expect(applyQuestionnaireAnswers).toHaveBeenCalledOnce();
    expect(facet.run).not.toHaveBeenCalled();
  });

  it("shows a saved questionnaire answer missing from current options", () => {
    const projections = {
      projections: [
        {
          trackerId: "EXAMPLE",
          displayName: "Example Tracker",
          questionnaire: [
            { key: "edition", label: "Edition", options: ["Standard", "Extended"], required: true },
          ],
        },
      ],
    } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>;
    renderPage(
      facetFor({
        projections,
        questionnaires: projections.projections,
        questionnaireAnswers: { EXAMPLE: { edition: "Legacy" } },
      }),
    );

    fireEvent.click(screen.getByText(/Example Tracker/, { selector: "summary" }));
    expect(screen.getByRole("combobox", { name: "Edition *" })).toHaveValue("Legacy");
    expect(screen.getByRole("combobox", { name: "Edition *" })).not.toHaveAttribute(
      "aria-describedby",
    );
    expect(screen.getByRole("option", { name: "Legacy (saved)" })).toBeInTheDocument();
  });

  it.each([
    { faviconOnly: false, useFavicons: true, visibleName: true },
    { faviconOnly: true, useFavicons: true, visibleName: false },
    { faviconOnly: true, useFavicons: false, visibleName: true },
  ])(
    "keeps tracker choices named with faviconOnly=$faviconOnly and useFavicons=$useFavicons",
    ({ faviconOnly, useFavicons, visibleName }) => {
      render(
        <DupeCheckPage
          facet={facetFor()}
          sourcePath="C:\\media\\Example"
          trackerUploadItems={[{ name: "EXAMPLE", config: {} }]}
          trackerIconSrcByName={{}}
          submissionExclusions={[]}
          workflowComplete={false}
          faviconOnly={faviconOnly}
          useFavicons={useFavicons}
        />,
      );
      const choice = screen.getByRole("checkbox", { name: "EXAMPLE" });
      expect(choice).toHaveAttribute("aria-checked", "true");
      const labels = choice.querySelectorAll("span.flex");
      const label = labels[labels.length - 1];
      expect(label).not.toBeNull();
      expect(
        [...(label?.childNodes ?? [])].some(
          (node) => node.nodeType === Node.TEXT_NODE && node.textContent?.trim() === "EXAMPLE",
        ),
      ).toBe(visibleName);
    },
  );
  it("forwards duplicate-check intent through the facet", () => {
    const run = vi.fn(async () => true);
    renderPage(facetFor({}, { run }));

    fireEvent.click(screen.getByRole("button", { name: "Run dupe check" }));
    expect(run).toHaveBeenCalledOnce();
  });

  it("shows an all-uploaded terminal outcome without duplicate results or upload actions", () => {
    const run = vi.fn(async () => true);
    render(
      <DupeCheckPage
        facet={facetFor({ selectedTrackers: [] }, { run })}
        sourcePath="C:\\media\\Example"
        trackerUploadItems={[{ name: "HDS", config: {} }]}
        trackerIconSrcByName={{}}
        submissionExclusions={[
          {
            trackerId: "HDS",
            reason: "already_uploaded",
            confirmedAt: "2026-09-19T00:00:00Z",
          },
        ]}
        workflowComplete
      />,
    );

    const exclusions = screen.getByLabelText("Submission exclusions");
    expect(exclusions).toHaveTextContent("HDS");
    expect(exclusions).toHaveTextContent("Already uploaded");
    expect(screen.getByRole("status")).toHaveTextContent(
      "All selected trackers were already uploaded. No upload is needed.",
    );
    expect(screen.queryByText("No dupe results yet.")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Run dupe check" })).toBeDisabled();
    expect(run).not.toHaveBeenCalled();
  });

  it("keeps name review in the tracker card without blocking duplicate checking", () => {
    const run = vi.fn(async () => true);
    const confirmReleaseName = vi.fn();
    const acknowledgeReleaseName = vi.fn(async () => true);
    renderPage(
      facetFor(
        {
          selectedTrackers: ["AR"],
          assessment: {
            results: [
              {
                trackerId: "AR",
                status: "completed",
                decision: "no_match",
                matches: [],
              },
            ],
          } as unknown as NonNullable<DuplicatesFacet["view"]["assessment"]>,
          projections: {
            projections: [
              {
                trackerId: "AR",
                displayName: "AR",
                uploadReleaseName: "Example.Release.2026-GRP",
                policyDecisions: [
                  {
                    code: "release_name_confirmation",
                    decision: "confirmation_required",
                    blocking: false,
                  },
                ],
              },
            ],
          } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
        },
        { acknowledgeReleaseName, run, confirmReleaseName },
      ),
      ["AR"],
    );

    expect(screen.queryByLabelText("Release name confirmation")).not.toBeInTheDocument();
    const input = screen.getByRole("textbox", { name: "Release name for AR" });
    expect(input).toHaveValue("Example.Release.2026-GRP");
    fireEvent.change(input, { target: { value: "Example.Release.2026.EDIT-GRP" } });
    expect(confirmReleaseName).toHaveBeenCalledWith("AR", "Example.Release.2026.EDIT-GRP");
    fireEvent.click(screen.getByRole("switch", { name: "Confirm release name for AR" }));
    expect(acknowledgeReleaseName).toHaveBeenCalledWith("AR", true);
    expect(run).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Run dupe check" }));
    expect(run).toHaveBeenCalledOnce();
  });

  it("allows a confirmed tracker name to be toggled back off", () => {
    const acknowledgeReleaseName = vi.fn(async () => true);
    renderPage(
      facetFor(
        {
          selectedTrackers: ["AR"],
          assessment: {
            results: [
              {
                trackerId: "AR",
                status: "completed",
                decision: "no_match",
                matches: [],
              },
            ],
          } as unknown as NonNullable<DuplicatesFacet["view"]["assessment"]>,
          projections: {
            projections: [
              {
                trackerId: "AR",
                displayName: "AR",
                uploadReleaseName: "Example.Release.2026-GRP",
                policyDecisions: [
                  {
                    code: "release_name_confirmation",
                    decision: "confirmed",
                    blocking: false,
                  },
                ],
              },
            ],
          } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
        },
        { acknowledgeReleaseName },
      ),
      ["AR"],
    );

    const toggle = screen.getByRole("switch", { name: "Confirm release name for AR" });
    expect(toggle).toBeChecked();
    expect(toggle).toBeEnabled();
    fireEvent.click(toggle);
    expect(acknowledgeReleaseName).toHaveBeenCalledWith("AR", false);
  });

  it("shows only tracker names changed from canonical naming", () => {
    renderPage(
      facetFor({
        selectedTrackers: ["RENAMED", "UNCHANGED"],
        projections: {
          projections: [
            {
              trackerId: "RENAMED",
              displayName: "Renamed",
              canonicalReleaseName: "Example.Release.2026-GRP",
              uploadReleaseName: "Example.Release.2026.RENAMED-GRP",
              duplicateCriteria: { name: "Example Release 2026 SEARCH" },
            },
            {
              trackerId: "UNCHANGED",
              displayName: "Unchanged",
              canonicalReleaseName: "Example.Release.2026-GRP",
              uploadReleaseName: "Example.Release.2026-GRP",
              duplicateCriteria: { name: "Example.Release.2026-GRP" },
            },
          ],
        } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
      }),
      ["RENAMED", "UNCHANGED"],
    );

    const names = screen.getByLabelText("Modified tracker names for RENAMED");
    expect(within(names).getByText("Example.Release.2026-GRP")).toBeInTheDocument();
    expect(within(names).getByText("Example.Release.2026.RENAMED-GRP")).toBeInTheDocument();
    expect(within(names).getByText("Example Release 2026 SEARCH")).toBeInTheDocument();
    expect(screen.queryByLabelText("Modified tracker names for UNCHANGED")).not.toBeInTheDocument();
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument();
  });

  it.each(["release_name_override", "release_name_override_generated"])(
    "renders %s from the current projection when the effective name is unchanged",
    (code) => {
      const projection = (policyDecisions: object[]) =>
        ({
          projections: [
            {
              trackerId: "EXAMPLE",
              displayName: "Example",
              canonicalReleaseName: "Example.Release.2026.1080p-GRP",
              uploadReleaseName: "Example.Release.2026.1080p-GRP",
              policyDecisions,
              readiness: "ready",
            },
          ],
        }) as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>;
      const notice = {
        code,
        decision: "enforced",
        blocking: false,
        namingRole: "year",
        namingRuleId: "example/year/v1",
        message: "Example requires the provider year in release names.",
      };
      const rendered = renderPage(facetFor({ projections: projection([notice]) }));

      const names = screen.getByLabelText("Effective tracker names for EXAMPLE");
      expect(within(names).getByText("Example.Release.2026.1080p-GRP")).toBeInTheDocument();
      expect(
        within(screen.getByLabelText("Tracker naming notices for EXAMPLE")).getByText(
          notice.message,
        ),
      ).toBeInTheDocument();

      const updatedMessage = "Example now requires its current provider year in release names.";
      rendered.rerender(
        <DupeCheckPage
          facet={facetFor({
            projections: projection([{ ...notice, message: updatedMessage }]),
          })}
          sourcePath="C:\\media\\Example"
          trackerUploadItems={[{ name: "EXAMPLE", config: {} }]}
          trackerIconSrcByName={{}}
          submissionExclusions={[]}
          workflowComplete={false}
        />,
      );

      expect(screen.queryByText(notice.message)).not.toBeInTheDocument();
      expect(screen.getByText(updatedMessage)).toBeInTheDocument();

      rendered.rerender(
        <DupeCheckPage
          facet={facetFor({ projections: projection([]) })}
          sourcePath="C:\\media\\Example"
          trackerUploadItems={[{ name: "EXAMPLE", config: {} }]}
          trackerIconSrcByName={{}}
          submissionExclusions={[]}
          workflowComplete={false}
        />,
      );

      expect(screen.queryByLabelText("Tracker naming notices for EXAMPLE")).not.toBeInTheDocument();
      expect(
        screen.queryByLabelText("Effective tracker names for EXAMPLE"),
      ).not.toBeInTheDocument();
    },
  );

  it("owns tracker selection and blocks execution while selection is empty", () => {
    const chooseTrackers = vi.fn();
    renderPage(facetFor({ selectedTrackers: [] }, { chooseTrackers }));

    expect(screen.getByRole("button", { name: "Run dupe check" })).toBeDisabled();
    fireEvent.click(screen.getByRole("checkbox", { name: "EXAMPLE" }));
    expect(chooseTrackers).toHaveBeenCalledWith(["EXAMPLE"]);
  });

  it("leaves running progress to the release layout and blocks tracker changes", () => {
    const chooseTrackers = vi.fn();
    renderPage(
      facetFor(
        {
          status: "running",
          completed: 1,
          total: 3,
          selectedTrackers: ["EXAMPLE", "SECOND", "THIRD"],
        },
        { chooseTrackers },
      ),
      ["EXAMPLE", "SECOND", "THIRD"],
    );

    expect(screen.getByRole("button", { name: "Checking 1/3..." })).toBeDisabled();
    const tracker = screen.getByRole("checkbox", { name: "EXAMPLE" });
    expect(tracker).toBeDisabled();
    fireEvent.click(tracker);
    expect(chooseTrackers).not.toHaveBeenCalled();
    expect(screen.queryByRole("progressbar")).not.toBeInTheDocument();
  });

  it("keeps duplicate operation progress out of the persistent release layout", () => {
    const operation: WorkflowOperationStatus = {
      id: "operation-1",
      workflowId: "workflow-1",
      revision: 3,
      sequence: 2,
      command: "check_duplicates",
      operation: "duplicate_check",
      phase: "duplicate_check",
      status: "failed",
      progress: 100,
      completed: 1,
      total: 1,
      message: "Operation failed.",
      failures: [
        {
          failure: {
            Code: "tracker_unavailable",
            Operation: "duplicate_check",
            Message: "Tracker duplicate checking is temporarily unavailable.",
            Recovery: "retry_operation",
          },
        },
      ],
      events: [
        {
          sequence: 2000,
          workflowId: "workflow-1",
          operationId: "operation-1",
          command: "check_duplicates",
          phase: "duplicate_check",
          scope: "workflow",
          scopeId: "workflow-1",
          lifecycle: "running",
          state: "running",
          disposition: "none",
          severity: "debug",
          message: "Checking tracker duplicate evidence.",
          timestamp: "2026-07-21T00:00:01Z",
        },
        {
          sequence: 2001,
          workflowId: "workflow-1",
          operationId: "operation-1",
          command: "check_duplicates",
          phase: "duplicate_check",
          scope: "tracker",
          scopeId: "EXAMPLE",
          lifecycle: "terminal",
          state: "failed",
          disposition: "failed",
          severity: "error",
          failureCode: "tracker_unavailable",
          recovery: "retry_operation",
          message: "Tracker duplicate checking is temporarily unavailable.",
          timestamp: "2026-07-21T00:00:01Z",
        },
      ],
      startedAt: "2026-07-21T00:00:00Z",
      updatedAt: "2026-07-21T00:00:01Z",
      completedAt: "2026-07-21T00:00:01Z",
    };

    render(
      <>
        <WorkflowOperationProgress operation={operation} />
        <DupeCheckPage
          facet={facetFor({ status: "running" })}
          sourcePath="C:\\media\\Example"
          trackerUploadItems={[{ name: "EXAMPLE", config: {} }]}
          trackerIconSrcByName={{}}
          submissionExclusions={[]}
          workflowComplete={false}
        />
      </>,
    );

    expect(screen.queryByRole("progressbar")).not.toBeInTheDocument();
    expect(
      screen.queryByText("Tracker duplicate checking is temporarily unavailable."),
    ).not.toBeInTheDocument();
  });

  it("shows one concise tracker blocker with modified names", () => {
    renderPage(
      facetFor({
        status: "ready",
        selectedTrackers: ["EXAMPLE"],
        projections: {
          projections: [
            {
              trackerId: "EXAMPLE",
              displayName: "Example Tracker",
              canonicalReleaseName: "Example Release 2026 1080p-GRP",
              uploadReleaseName: "Example.Release.2026.1080p-GRP",
              duplicateCriteria: { name: "Example Release 2026" },
              policyDecisions: [
                {
                  code: "movie_only",
                  decision: "ineligible",
                  blocking: true,
                  message: "Category TV is not movie.",
                },
              ],
              failures: [
                {
                  failure: {
                    Code: "no_eligible_trackers",
                    Operation: "duplicate_check",
                    Message: "Category TV is not movie.",
                    Recovery: "select_trackers",
                  },
                },
              ],
              readiness: "ineligible",
            },
          ],
        } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
        preflight: {
          results: [
            {
              trackerId: "EXAMPLE",
              state: "action_required",
              failures: [
                {
                  failure: {
                    Code: "tracker_auth_not_ready",
                    Operation: "duplicate_check",
                    Message: "Category TV is not movie.",
                    Recovery: "authenticate",
                  },
                },
              ],
            },
          ],
        } as unknown as NonNullable<DuplicatesFacet["view"]["preflight"]>,
      }),
    );

    expect(screen.getByText("Example Tracker")).toBeInTheDocument();
    expect(screen.getByText("Blocked")).toBeInTheDocument();
    expect(screen.getAllByText("Category TV is not movie.")).toHaveLength(1);
    expect(screen.queryByText("Projection ineligible")).not.toBeInTheDocument();
    expect(screen.queryByText("Preflight action_required")).not.toBeInTheDocument();
    const names = screen.getByLabelText("Modified tracker names for EXAMPLE");
    expect(within(names).getByText("Example Release 2026 1080p-GRP")).toBeInTheDocument();
    expect(within(names).getByText("Example.Release.2026.1080p-GRP")).toBeInTheDocument();
    expect(within(names).getByText("Example Release 2026")).toBeInTheDocument();
  });

  it("keeps only blocking policy reasons in compact tracker details", () => {
    renderPage(
      facetFor({
        status: "ready",
        projections: {
          projections: [
            {
              trackerId: "EXAMPLE",
              displayName: "Example Tracker",
              canonicalReleaseName: "Example Release 2026 1080p-GRP",
              uploadReleaseName: "Example.Release.2026.1080p-GRP",
              duplicateCriteria: { name: "Example Release 2026" },
              readiness: "ineligible",
              policyDecisions: [
                {
                  code: "release_name_policy",
                  decision: "standalone/example/v2",
                  blocking: false,
                },
                {
                  code: "container_support",
                  decision: "ineligible",
                  blocking: true,
                  disposition: "strict",
                  evidenceStatus: "complete",
                  message: "Selected container is not accepted.",
                },
                {
                  code: "release_identity",
                  decision: "ineligible",
                  blocking: true,
                  disposition: "waivable",
                  evidenceStatus: "partial",
                  message: "Release identity needs manual confirmation.",
                },
                {
                  code: "metadata_poster",
                  decision: "advisory",
                  blocking: false,
                  disposition: "advisory",
                  evidenceStatus: "unavailable",
                  message: "Poster metadata is not available.",
                },
              ],
            },
          ],
        } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
      }),
    );

    expect(screen.getByText("Selected container is not accepted.")).toBeInTheDocument();
    expect(screen.getByText("Release identity needs manual confirmation.")).toBeInTheDocument();
    expect(screen.queryByText("Strict blockers")).not.toBeInTheDocument();
    expect(screen.queryByText("Advisories")).not.toBeInTheDocument();
    expect(
      screen.queryByText("Warning: Poster metadata is not available."),
    ).not.toBeInTheDocument();
    expect(screen.queryByLabelText("EXAMPLE guidance warnings")).not.toBeInTheDocument();
    expect(screen.queryByRole("switch", { name: /Acknowledge warnings/ })).not.toBeInTheDocument();
    expect(screen.queryByText(/Evidence complete/)).not.toBeInTheDocument();
    expect(screen.queryByText("Canonical:")).not.toBeInTheDocument();
    expect(screen.queryByText("Tracker upload:")).not.toBeInTheDocument();
  });

  it.each([
    "guidance_release_history",
    "guidance_sp_pack_consistency",
    "guidance_api_key_expiry",
    "guidance_season_episode_eligibility",
    "language_compatibility_source",
  ])("collapses language guidance and %s while keeping safety notices visible", (guidanceCode) => {
    const evidenceWarnings = [
      ["package_extensions", "Complete package file evidence is required."],
      ["multi_season_package", "Complete season evidence is required."],
      ["required_assets", "Complete prepared-asset evidence is required."],
      ["single_file_folder", "Complete source-layout evidence is required."],
      ["media_constraints", "Complete technical media evidence is required."],
      ["metadata_poster", "Guidance — poster metadata is not available."],
    ];
    renderPage(
      facetFor({
        projections: {
          projections: [
            {
              trackerId: "EXAMPLE",
              displayName: "Example Tracker",
              readiness: "ineligible",
              policyDecisions: [
                ...evidenceWarnings.map(([code, message]) => ({
                  code,
                  decision: "advisory",
                  blocking: false,
                  disposition: "advisory",
                  evidenceStatus: "unavailable",
                  message,
                })),
                {
                  code: "language_track_metadata",
                  decision: "advisory",
                  blocking: false,
                  disposition: "advisory",
                  evidenceStatus: "partial",
                  message: "Guidance — review missing track titles.",
                },
                {
                  code: guidanceCode,
                  decision: "advisory",
                  blocking: false,
                  disposition: "advisory",
                  evidenceStatus: "partial",
                  message: "Guidance — review release history.",
                },
                {
                  code: "language_original",
                  decision: "ineligible",
                  blocking: true,
                  disposition: "strict",
                  message: "Original-language audio is required.",
                },
                {
                  code: "language_subtitles",
                  decision: "bypassed",
                  blocking: false,
                  disposition: "waivable",
                  message: "English subtitles are required.",
                },
              ],
            },
          ],
        } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
      }),
    );

    const guidance = screen.getByLabelText("EXAMPLE guidance warnings");
    const summary = within(guidance).getByText("Guidance (2)", { selector: "summary" });
    const warning = within(guidance).getByText("Warning: Guidance — review missing track titles.");
    expect(guidance).not.toHaveAttribute("open");
    expect(warning).not.toBeVisible();
    expect(screen.getByText("Original-language audio is required.")).toBeVisible();
    expect(
      screen.getByText("Debug mode bypassed this rule: English subtitles are required."),
    ).toBeVisible();
    for (const [, message] of evidenceWarnings) {
      expect(screen.queryByText(`Warning: ${message}`)).not.toBeInTheDocument();
    }
    fireEvent.click(summary);
    expect(guidance).toHaveAttribute("open");
    expect(warning).toBeVisible();
    expect(within(guidance).getByText("Warning: Guidance — review release history.")).toBeVisible();
    fireEvent.click(summary);
    expect(guidance).not.toHaveAttribute("open");
    expect(warning).not.toBeVisible();
  });

  it.each(["OE", "DVL", "OTW", "AITHER", "HHD"])(
    "uses the same warning acknowledgement toggle for %s",
    (tracker) => {
      const acknowledgeRules = vi.fn(async () => true);
      const projection = {
        trackerId: tracker,
        displayName: tracker,
        readiness: "blocked",
        waivableRuleFingerprint: "current-warnings",
        policyDecisions: [
          {
            code: "site_warning",
            decision: "authorization_required",
            blocking: true,
            disposition: "waivable",
            message: "Review this tracker's upload requirements.",
          },
          {
            code: "language_track_metadata",
            decision: "advisory",
            blocking: false,
            disposition: "advisory",
            message: "Guidance — review missing track titles.",
          },
        ],
        requiredActions: [
          {
            id: `authorize-${tracker}-rules`,
            kind: "authorize_rules",
            trackerId: tracker,
            status: "pending",
            workflowRevision: 4,
            prompt: "Review this tracker's upload requirements. Acknowledge these warnings?",
            createdAt: "2026-08-15T00:00:00Z",
          },
        ],
      };
      const view = {
        projections: {
          projections: [projection],
        } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
      };
      const { unmount } = renderPage(facetFor(view, { acknowledgeRules }), [tracker]);

      expect(screen.getByText("Tracker acknowledgement needed")).toBeInTheDocument();
      expect(screen.getByLabelText(`${tracker} guidance warnings`)).not.toHaveAttribute("open");
      const toggle = screen.getByRole("switch", { name: `Acknowledge warnings for ${tracker}` });
      expect(toggle).toBeVisible();
      expect(toggle).toHaveAttribute("aria-checked", "false");
      expect(screen.queryByRole("button", { name: /Upload .*anyway/ })).not.toBeInTheDocument();
      fireEvent.click(toggle);
      expect(acknowledgeRules).toHaveBeenLastCalledWith(tracker, true);
      unmount();

      projection.readiness = "ready";
      Object.assign(projection, { ruleAuthorizationFingerprint: "current-warnings" });
      projection.policyDecisions[0]!.decision = "authorized";
      projection.policyDecisions[0]!.blocking = false;
      projection.requiredActions[0]!.status = "resolved";
      renderPage(facetFor(view, { acknowledgeRules }), [tracker]);

      const acknowledged = screen.getByRole("switch", {
        name: `Acknowledge warnings for ${tracker}`,
      });
      expect(acknowledged).toHaveAttribute("aria-checked", "true");
      expect(screen.getByText(projection.requiredActions[0]!.prompt)).toBeInTheDocument();
      expect(screen.queryByText("Tracker acknowledgement needed")).not.toBeInTheDocument();
      fireEvent.click(acknowledged);
      expect(acknowledgeRules).toHaveBeenLastCalledWith(tracker, false);
    },
  );

  it.each(["strict", "stale", "busy"])("protects %s rule acknowledgement state", (state) => {
    const acknowledgeRules = vi.fn(async () => true);
    renderPage(
      facetFor(
        {
          status: state === "busy" ? "running" : "ready",
          projections: {
            projections: [
              {
                trackerId: "EXAMPLE",
                readiness: state === "strict" ? "ineligible" : "ready",
                waivableRuleFingerprint: "current-warnings",
                ruleAuthorizationFingerprint: state === "stale" ? "previous-warnings" : "",
                policyDecisions:
                  state === "strict"
                    ? [{ code: "strict_rule", disposition: "strict", blocking: true }]
                    : [],
                requiredActions: [
                  {
                    id: "authorize-example",
                    kind: "authorize_rules",
                    trackerId: "EXAMPLE",
                    status: state === "stale" ? "resolved" : "pending",
                    prompt: "Review tracker warnings.",
                  },
                ],
              },
            ],
          } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
        },
        { acknowledgeRules },
      ),
    );
    const toggle = screen.queryByRole("switch", { name: "Acknowledge warnings for EXAMPLE" });
    if (state === "busy") {
      expect(toggle).toBeDisabled();
      fireEvent.click(toggle!);
    } else {
      expect(toggle).not.toBeInTheDocument();
    }
    expect(acknowledgeRules).not.toHaveBeenCalled();
  });

  it("labels LST's empty-title exception as trumpable and acknowledges only that tracker", () => {
    const acknowledgeRules = vi.fn(async () => true);
    const prompt =
      "Trumpable release — missing English subtitles (LST). Original: Japanese; programme audio: Japanese. A compliant replacement may supersede this upload. Acknowledge these tracker warnings?";
    renderPage(
      facetFor(
        {
          selectedTrackers: ["LST", "BHD"],
          projections: {
            projections: [
              {
                trackerId: "LST",
                displayName: "LST",
                readiness: "blocked",
                waivableRuleFingerprint: "empty-title-current-generation",
                policyDecisions: [
                  { code: "language_subtitles_search", disposition: "waivable", blocking: true },
                ],
                requiredActions: [
                  {
                    id: "authorize-lst-current-generation",
                    trackerId: "LST",
                    kind: "authorize_rules",
                    status: "pending",
                    prompt,
                  },
                ],
              },
              { trackerId: "BHD", displayName: "BHD", readiness: "ready" },
            ],
          } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
        },
        { acknowledgeRules },
      ),
      ["LST", "BHD"],
    );
    expect(screen.getByText(prompt)).toBeInTheDocument();
    expect(
      screen.queryByRole("switch", { name: "Acknowledge warnings for BHD" }),
    ).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("switch", { name: "Acknowledge warnings for LST" }));
    expect(acknowledgeRules).toHaveBeenCalledExactlyOnceWith("LST", true);
  });

  it.each([
    [
      "BHD",
      "Prohibited — non-original, non-English programme dub",
      "For your personal release, create a separate remux without the prohibited extra programme track(s), retaining original and permitted secondary audio. Then prepare the new file again for fresh metadata and tracker checks.",
    ],
    [
      "BHD",
      "Prohibited — non-original, non-English programme dub",
      "Do not modify another group's release. Use a compliant source instead, then prepare that source again for fresh metadata and tracker checks.",
    ],
    [
      "AITHER",
      "Staff approval required — programme-audio exception",
      "Use a compliant source with the required programme audio; do not remove original or sole programme audio. Then prepare the new source again for fresh metadata and tracker checks.",
    ],
    ["LST", "Unresolved — complete title-wide search is required", ""],
  ])(
    "keeps %s language blocks separate from warning acknowledgement",
    (tracker, label, remediation) => {
      const acknowledgeRules = vi.fn(async () => true);
      const reason =
        `${label} (${tracker}). Original: Japanese; programme audio: Japanese, English, German. ${remediation}`.trim();
      renderPage(
        facetFor(
          {
            selectedTrackers: [tracker],
            projections: {
              projections: [
                {
                  trackerId: tracker,
                  displayName: tracker,
                  readiness: "ineligible",
                  // Even an independently acknowledged warning cannot remove this block.
                  waivableRuleFingerprint: "acknowledged-warning",
                  ruleAuthorizationFingerprint: "acknowledged-warning",
                  policyDecisions: [
                    {
                      code: "language_extra_dub",
                      decision: "ineligible",
                      disposition: "strict",
                      blocking: true,
                      message: reason,
                    },
                    {
                      code: "language_subtitles",
                      decision: "authorized",
                      disposition: "waivable",
                      blocking: false,
                    },
                  ],
                  requiredActions: [],
                },
              ],
            } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
          },
          { acknowledgeRules },
        ),
        [tracker],
      );
      expect(screen.getByText(reason)).toBeInTheDocument();
      expect(screen.getByText("Blocked")).toBeInTheDocument();
      expect(
        screen.queryByRole("switch", { name: `Acknowledge warnings for ${tracker}` }),
      ).not.toBeInTheDocument();
      expect(acknowledgeRules).not.toHaveBeenCalled();
    },
  );

  it("does not invent a language acknowledgement for exempt full-disc backend results", () => {
    renderPage(
      facetFor({
        selectedTrackers: ["LST"],
        projections: {
          projections: [
            { trackerId: "LST", readiness: "ready", policyDecisions: [], requiredActions: [] },
          ],
        } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
      }),
      ["LST"],
    );
    expect(
      screen.queryByRole("switch", { name: "Acknowledge warnings for LST" }),
    ).not.toBeInTheDocument();
    expect(screen.queryByText("Blocked")).not.toBeInTheDocument();
    expect(
      screen.queryByText(/Trumpable release|Staff approval required|missing English subtitles/),
    ).not.toBeInTheDocument();
  });

  it("shows backend debug-bypassed language decisions without a waiver or strict block", () => {
    const message =
      "Prohibited — non-original, non-English programme dub: German (BHD). Original: Japanese; programme audio: Japanese, English, German.";
    renderPage(
      facetFor({
        selectedTrackers: ["BHD"],
        projections: {
          projections: [
            {
              trackerId: "BHD",
              readiness: "ready",
              policyDecisions: [
                {
                  code: "language_extra_dub",
                  decision: "bypassed",
                  disposition: "strict",
                  blocking: false,
                  message,
                },
              ],
              requiredActions: [],
            },
          ],
        } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
      }),
      ["BHD"],
    );
    expect(screen.getByLabelText("BHD debug policy decisions")).toHaveTextContent(
      `Debug mode bypassed this rule: ${message}`,
    );
    expect(
      screen.queryByRole("switch", { name: "Acknowledge warnings for BHD" }),
    ).not.toBeInTheDocument();
    expect(screen.queryByText("Blocked")).not.toBeInTheDocument();
  });

  it("renders auth failure as retryable blocked lane evidence without an action card", () => {
    const authFailure = {
      failure: {
        Code: "tracker_auth_required",
        Operation: "duplicate_check",
        Message:
          "Tracker authentication is not ready for this attempt. Resolve authentication outside the upload workflow, then restart it.",
        Recovery: "authenticate_trackers",
      },
      trackerId: "BETA",
    };
    renderPage(
      facetFor({
        status: "ready",
        selectedTrackers: ["ALPHA", "BETA"],
        projections: {
          projections: [
            {
              trackerId: "ALPHA",
              displayName: "Alpha",
              uploadReleaseName: "Example.Release.2026.ALPHA-GRP",
              readiness: "ready",
            },
            {
              trackerId: "BETA",
              displayName: "Beta",
              uploadReleaseName: "Example.Release.2026.BETA-GRP",
              readiness: "blocked",
              dupeReady: false,
              uploadReady: false,
              failures: [authFailure],
            },
          ],
        } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
        preflight: {
          results: [
            { trackerId: "ALPHA", state: "ready", authReady: true },
            {
              trackerId: "BETA",
              state: "retryable",
              authReady: false,
              failures: [authFailure],
            },
          ],
        } as unknown as NonNullable<DuplicatesFacet["view"]["preflight"]>,
        assessment: {
          results: [
            {
              trackerId: "ALPHA",
              status: "completed",
              decision: "no_match",
              matches: [],
            },
            {
              trackerId: "BETA",
              status: "skipped",
              decision: "skipped",
              matches: [],
              failures: [authFailure],
            },
          ],
        } as unknown as NonNullable<DuplicatesFacet["view"]["assessment"]>,
      }),
      ["ALPHA", "BETA"],
    );

    expect(screen.getByText("Blocked")).toBeInTheDocument();
    expect(
      screen.getAllByText(
        "Tracker authentication is not ready for this attempt. Resolve authentication outside the upload workflow, then restart it.",
      ),
    ).toHaveLength(1);
    expect(screen.queryByText(/authenticate this tracker/i)).not.toBeInTheDocument();
    expect(screen.getByText("Alpha")).toBeInTheDocument();
  });

  it("strictly blocks in-client matches and keeps remote ignore decisions optional", () => {
    const setIgnored = vi.fn();
    renderPage(
      facetFor(
        {
          status: "ready",
          selectedTrackers: ["AITHER", "REMOTE"],
          assessment: {
            results: [
              {
                trackerId: "AITHER",
                uploadReleaseName: "Example.Release.S01E01.1080p-GRP",
                matches: [{ id: "123", name: "Strict match", reason: "in_client" }],
                decision: "accepted",
                status: "completed",
              },
              {
                trackerId: "REMOTE",
                requiresStaffToken: true,
                uploadReleaseName: "Example.Release.S01E01.1080p-GRP",
                matches: [
                  {
                    id: "456",
                    name: "Exact match",
                    reason: "exact_identity",
                    relation: "exact_duplicate",
                  },
                  {
                    id: "457",
                    name: "Uncertain match",
                    reason: "candidate_content_scope_missing",
                    relation: "insufficient_evidence",
                  },
                ],
                decision: "accepted",
                status: "completed",
              },
            ],
          } as unknown as NonNullable<DuplicatesFacet["view"]["assessment"]>,
          projections: {
            projections: ["AITHER", "REMOTE"].map((trackerId) => ({
              trackerId,
              displayName: trackerId,
              canonicalReleaseName: "Example Release S01E01 1080p-GRP",
              uploadReleaseName: "Example.Release.S01E01.1080p-GRP",
              policyDecisions:
                trackerId === "AITHER"
                  ? [
                      {
                        code: "release_name_confirmation",
                        decision: "confirmation_required",
                        blocking: false,
                      },
                    ]
                  : [],
              requiredActions:
                trackerId === "AITHER"
                  ? [
                      {
                        id: "stale-authorize-aither",
                        kind: "authorize_rules",
                        trackerId,
                        status: "pending",
                        prompt: "Upload to AITHER anyway?",
                        workflowRevision: 4,
                        createdAt: "2026-08-15T00:00:00Z",
                      },
                    ]
                  : [],
              readiness: trackerId === "AITHER" ? "ineligible" : "ready",
            })),
          } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
          preflight: {
            results: ["AITHER", "REMOTE"].map((trackerId) => ({
              trackerId,
              state: trackerId === "AITHER" ? "action_required" : "ready",
            })),
          } as unknown as NonNullable<DuplicatesFacet["view"]["preflight"]>,
        },
        { setIgnored },
      ),
      ["AITHER", "REMOTE"],
    );

    expect(screen.getByText("In client")).toBeInTheDocument();
    expect(screen.getByText("Already in client: Strict match")).toBeInTheDocument();
    expect(
      screen.queryByRole("switch", { name: "Acknowledge warnings for AITHER" }),
    ).not.toBeInTheDocument();
    const inClientCard = screen.getByRole("heading", { name: "AITHER" }).closest("article");
    expect(within(inClientCard as HTMLElement).queryByText("Canonical:")).not.toBeInTheDocument();
    expect(
      within(inClientCard as HTMLElement).queryByText("Tracker upload:"),
    ).not.toBeInTheDocument();
    expect(
      within(inClientCard as HTMLElement).queryByRole("textbox", {
        name: "Release name for AITHER",
      }),
    ).not.toBeInTheDocument();
    expect(
      within(inClientCard as HTMLElement).queryByRole("switch", {
        name: "Confirm release name for AITHER",
      }),
    ).not.toBeInTheDocument();
    expect(screen.queryByText("Strict match")).not.toBeInTheDocument();
    expect(
      screen.queryByRole("checkbox", { name: "Ignore dupes for AITHER" }),
    ).not.toBeInTheDocument();
    const optional = screen.getByRole("switch", { name: "Confirm staff-issued token for REMOTE" });
    expect(optional).not.toBeChecked();
    fireEvent.click(optional);
    expect(setIgnored).toHaveBeenCalledWith("REMOTE", true);
  });

  it("renders per-candidate relations and uses distinct incomplete-evidence acknowledgement", () => {
    const setIgnored = vi.fn();
    renderPage(
      facetFor(
        {
          status: "ready",
          assessment: {
            results: [
              {
                trackerId: "EXAMPLE",
                uploadReleaseName: "Example.Release.2026.2160p-GRP",
                decision: "pending",
                status: "blocked",
                policyId: "example/duplicate/v1",
                search: {
                  complete: false,
                  pages: 2,
                  candidateCount: 2,
                  warnings: ["Tracker result limit prevented a complete search."],
                },
                matches: [
                  {
                    id: "1",
                    name: "Example.Release.2026.2160p.DV.HDR-GRP",
                    relation: "proposed_trumps",
                    reasons: [{ code: "broader_hdr_compatibility" }],
                    hdr: {
                      formats: ["dolby_vision", "hdr10"],
                      origin: "tracker_api",
                      status: "complete",
                    },
                    evidenceStatus: "complete",
                    pack: false,
                    internal: false,
                    trumpable: false,
                  },
                  {
                    id: "2",
                    name: "Example.Release.2026.2160p.Unknown-GRP",
                    relation: "insufficient_evidence",
                    reasons: [{ code: "candidate_hdr_missing" }],
                    hdr: { origin: "unknown", status: "missing" },
                    evidenceStatus: "missing",
                    pack: false,
                    internal: false,
                    trumpable: false,
                  },
                ],
              },
            ],
          } as unknown as NonNullable<DuplicatesFacet["view"]["assessment"]>,
          projections: {
            projections: [
              {
                trackerId: "EXAMPLE",
                displayName: "Example",
                uploadReleaseName: "Example.Release.2026.2160p-GRP",
                readiness: "ready",
              },
            ],
          } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
          preflight: {
            results: [{ trackerId: "EXAMPLE", state: "ready" }],
          } as unknown as NonNullable<DuplicatesFacet["view"]["preflight"]>,
        },
        { setIgnored },
      ),
    );

    expect(screen.getByText("proposed trumps")).toBeInTheDocument();
    expect(screen.getByText("insufficient evidence")).toBeInTheDocument();
    expect(screen.queryByText(/HDR:/)).not.toBeInTheDocument();
    expect(screen.queryByText("broader_hdr_compatibility")).not.toBeInTheDocument();
    expect(
      screen.getByText("Tracker result limit prevented a complete search."),
    ).toBeInTheDocument();
    expect(screen.queryByRole("switch", { name: "Ignore dupes for EXAMPLE" })).toBeNull();
    const acknowledge = screen.getByRole("switch", {
      name: "Acknowledge dupe risk for EXAMPLE",
    });
    fireEvent.click(acknowledge);
    expect(setIgnored).toHaveBeenCalledWith("EXAMPLE", true);
  });

  it("keeps proven coexistence out of the default action list and candidate count", () => {
    renderPage(
      facetFor({
        status: "ready",
        assessment: {
          results: [
            {
              trackerId: "EXAMPLE",
              uploadReleaseName: "Example.Release.2026.1080p.WEB-DL-GRP",
              decision: "no_match",
              status: "completed",
              search: { complete: true, pages: 1, candidateCount: 1 },
              matches: [
                {
                  id: "1",
                  name: "Example.Release.2026.2160p.Remux-GRP",
                  relation: "coexists",
                  reasons: [{ code: "different_resolution" }],
                  resolution: "2160p",
                  pack: false,
                  internal: false,
                  trumpable: false,
                },
              ],
            },
          ],
        } as unknown as NonNullable<DuplicatesFacet["view"]["assessment"]>,
        projections: {
          projections: [
            {
              trackerId: "EXAMPLE",
              displayName: "Example",
              uploadReleaseName: "Example.Release.2026.1080p.WEB-DL-GRP",
              readiness: "ready",
            },
          ],
        } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
        preflight: {
          results: [{ trackerId: "EXAMPLE", state: "ready" }],
        } as unknown as NonNullable<DuplicatesFacet["view"]["preflight"]>,
      }),
    );

    expect(screen.getByText("No dupes")).toBeInTheDocument();
    expect(screen.queryByText("Example.Release.2026.2160p.Remux-GRP")).not.toBeInTheDocument();
    expect(screen.queryByRole("switch", { name: "Ignore dupes for EXAMPLE" })).toBeNull();
  });

  it("allows explicit risk acknowledgement when an incomplete search returns no candidates", () => {
    const setIgnored = vi.fn();
    renderPage(
      facetFor(
        {
          status: "ready",
          assessment: {
            results: [
              {
                trackerId: "EXAMPLE",
                uploadReleaseName: "Example.Release.2026.2160p-GRP",
                decision: "pending",
                status: "blocked",
                search: { complete: false, pages: 2, candidateCount: 0 },
                matches: [],
              },
            ],
          } as unknown as NonNullable<DuplicatesFacet["view"]["assessment"]>,
          projections: {
            projections: [
              {
                trackerId: "EXAMPLE",
                displayName: "Example",
                uploadReleaseName: "Example.Release.2026.2160p-GRP",
                readiness: "ready",
              },
            ],
          } as unknown as NonNullable<DuplicatesFacet["view"]["projections"]>,
          preflight: {
            results: [{ trackerId: "EXAMPLE", state: "ready" }],
          } as unknown as NonNullable<DuplicatesFacet["view"]["preflight"]>,
        },
        { setIgnored },
      ),
    );

    const acknowledge = screen.getByRole("switch", {
      name: "Acknowledge dupe risk for EXAMPLE",
    });
    fireEvent.click(acknowledge);
    expect(setIgnored).toHaveBeenCalledWith("EXAMPLE", true);
  });
});
