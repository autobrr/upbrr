// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { InputFacet } from "../../releaseSession/types";
import type {
  IMDBMetadata,
  MetadataPreview,
  ProviderDisplay,
  ProviderDisplaySummary,
  TMDBMetadata,
  TVDBMetadata,
  TVmazeMetadata,
} from "../../types";
import { emptyExternalIdentity } from "../../utils/canonicalIdentity";
import { InputCorrectionEditor } from "./InputCorrectionEditor";
import InputPage from "./index";
import { ProviderCandidates } from "./ProviderCandidates";

afterEach(cleanup);

const resolverCandidate = {
  Provider: "tmdb",
  ID: 808,
  Title: "Fallback Example",
  OriginalTitle: "",
  Year: 2024,
  Category: "movie",
  MediaType: "Movie",
  Overview: "",
  PosterURL: "",
  Similarity: 0,
};

it.each(["complete", "unavailable"])(
  "retains resolver candidates when the submitted provider search is %s with no matches",
  async (status) => {
    const user = userEvent.setup();
    const base = readyInputFacet(1);
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        intent: { ...base.view.intent, identity: { IMDBID: 0, TVmazeID: 404 } },
        preview: {
          ...base.view.preview!,
          Identity: { ...base.view.preview!.Identity, TMDBID: 0, IMDBID: 0 },
          Diagnostics: [
            {
              Code: "external_identity_candidates",
              Severity: "info",
              Message: "provider candidates were considered during identity resolution",
              Candidates: [
                resolverCandidate,
                {
                  ...resolverCandidate,
                  Provider: "imdb",
                  ID: 222,
                  Category: "",
                  Title: "IMDb Fallback",
                },
              ],
            },
          ],
        },
        providerSearch: {
          status: "ready",
          error: "",
          result: {
            Query: "Example 2025",
            Category: "movie",
            Providers: ["tmdb", "imdb"].map((Provider) => ({
              Provider,
              Query: "Example",
              Year: 2025,
              Category: "movie",
              Status: status,
              Candidates: [],
            })),
          },
        },
      },
    };
    render(<InputPage facet={facet} {...inputPageProps()} showExternalIDInputUI />);
    const radio = screen.getByRole("checkbox", {
      name: "Select TMDB Fallback Example 2024, ID 808",
    });
    expect(within(radio.closest("article")!).getByText("From metadata resolution")).toBeVisible();
    expect(screen.getByText("Results for “Example 2025”")).toBeVisible();
    expect(
      screen.getByText(
        status === "unavailable"
          ? "Provider search unavailable. Retry the search."
          : "No TMDB matches for this search.",
      ),
    ).toBeVisible();
    await user.type(screen.getByRole("textbox", { name: "Search query" }), " unsent draft");
    expect(facet.searchProviders).not.toHaveBeenCalled();
    await user.click(radio);
    expect(facet.changeIdentity).toHaveBeenCalledExactlyOnceWith({
      IMDBID: 0,
      TVmazeID: 404,
      TMDBID: 808,
    });
    expect(facet.changeMetadata).not.toHaveBeenCalled();
    expect(facet.changeReleaseName).not.toHaveBeenCalled();
    await user.click(screen.getByRole("tab", { name: "IMDb (1)" }));
    expect(
      screen.getByRole("checkbox", { name: "Select IMDb IMDb Fallback 2024, ID 222" }),
    ).toBeVisible();
  },
);

it("keeps resolver provenance and provider IDs distinct across repeated searches and context changes", () => {
  const base = readyInputFacet(1);
  const preview = {
    ...base.view.preview!,
    Diagnostics: [
      {
        Code: "external_identity_candidates",
        Severity: "info",
        Message: "Resolver choices",
        Candidates: [
          resolverCandidate,
          { ...resolverCandidate, ID: 809, Title: "Other Resolver Choice" },
          { ...resolverCandidate, ID: 809, Title: "Duplicate Resolver Choice" },
          { ...resolverCandidate, Provider: "imdb", Category: "", Title: "IMDb Resolver Choice" },
          { ...resolverCandidate, ID: 0, Title: "Invalid Choice" },
          { ...resolverCandidate, ID: 810, Title: "TV Choice", Category: "tv" },
        ],
      },
      {
        Code: "another_diagnostic",
        Severity: "info",
        Message: "Not identity choices",
        Candidates: [{ ...resolverCandidate, ID: 811, Title: "Unrelated Choice" }],
      },
    ],
  };
  const facet: InputFacet = {
    ...base,
    view: {
      ...base.view,
      preview,
      providerSearch: {
        status: "ready",
        error: "",
        result: {
          Query: "New Example 2025",
          Category: "movie",
          Providers: [
            {
              Provider: "tmdb",
              Query: "New Example",
              Year: 2025,
              Category: "movie",
              Status: "complete",
              Candidates: [{ ...resolverCandidate, Title: "Enriched Search Choice", Year: 2025 }],
            },
          ],
        },
      },
    },
  };
  const panel = (value: InputFacet, category = "MOVIE") => (
    <ProviderCandidates
      facet={value}
      initialQuery="New Example 2025"
      category={category}
      needsSelection
      loading={false}
      onRefresh={vi.fn()}
      onPosterOpen={vi.fn()}
    />
  );
  const { rerender } = render(panel(facet));
  expect(screen.getAllByRole("checkbox")).toHaveLength(2);
  expect(screen.getByRole("tab", { name: "TMDB (2)" })).toBeVisible();
  expect(screen.getByRole("tab", { name: "IMDb (1)" })).toBeVisible();
  expect(screen.queryByText("Fallback Example")).not.toBeInTheDocument();
  const searched = screen.getByRole("checkbox", {
    name: "Select TMDB Enriched Search Choice 2025, ID 808",
  });
  expect(
    within(searched.closest("article")!).queryByText("From metadata resolution"),
  ).not.toBeInTheDocument();
  expect(screen.getAllByText("From metadata resolution")).toHaveLength(1);

  rerender(
    panel({
      ...facet,
      view: {
        ...facet.view,
        providerSearch: { status: "idle", result: null, error: "Search canceled." },
      },
    }),
  );
  expect(screen.getAllByRole("checkbox")).toHaveLength(2);
  expect(screen.getByText("Search canceled.")).toBeVisible();
  expect(screen.queryByText(/Results for/)).not.toBeInTheDocument();
  expect(screen.getAllByText("From metadata resolution")).toHaveLength(2);
  expect(facet.changeIdentity).not.toHaveBeenCalled();

  rerender(panel(facet, "TV"));
  expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
  rerender(
    panel({
      ...facet,
      view: {
        ...facet.view,
        preview: null,
        providerSearch: { status: "idle", result: null, error: "" },
      },
    }),
  );
  expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
});

it("keeps candidate inspection and draft search separate from pending identity corrections", async () => {
  const user = userEvent.setup();
  const base = readyInputFacet(1);
  let facet: InputFacet = {
    ...base,
    view: {
      ...base.view,
      intent: { ...base.view.intent, identity: { IMDBID: 777, TVDBID: 0 } },
      providerSearch: {
        status: "ready",
        error: "",
        result: {
          Query: "Example",
          Category: "tv",
          Providers: [
            {
              Provider: "tmdb",
              Query: "Example",
              Year: 0,
              Category: "tv",
              Status: "complete",
              Candidates: Array.from({ length: 9 }, (_, i) => ({
                Provider: "tmdb",
                ID: i + 1,
                Title: `Example ${i + 1}`,
                OriginalTitle: "",
                Year: 2025,
                Category: "tv",
                MediaType: "TV",
                Overview: "",
                PosterURL: i === 0 ? "/broken.png" : "",
                Similarity: 0,
              })),
            },
            {
              Provider: "imdb",
              Query: "Example",
              Year: 0,
              Category: "tv",
              Status: "unavailable",
              Candidates: [],
            },
            {
              Provider: "tvdb",
              Query: "Example",
              Year: 0,
              Category: "tv",
              Status: "complete",
              Candidates: [
                {
                  Provider: "tvdb",
                  ID: 303,
                  Title: "Example Series",
                  OriginalTitle: "",
                  Year: 0,
                  Category: "tv",
                  MediaType: "TV",
                  Overview: "",
                  PosterURL: "",
                  Similarity: 0,
                  RuntimeMinutes: 42,
                  RuntimeKind: "average_episode",
                },
              ],
            },
          ],
        },
      },
    },
  };
  const refresh = vi.fn();
  const openPoster = vi.fn();
  const panel = () => (
    <ProviderCandidates
      facet={facet}
      initialQuery="Example"
      category="TV"
      needsSelection
      loading={false}
      onRefresh={refresh}
      onPosterOpen={openPoster}
    />
  );
  const { rerender } = render(panel());
  vi.mocked(facet.changeIdentity).mockImplementation((identity) => {
    facet = { ...facet, view: { ...facet.view, intent: { ...facet.view.intent, identity } } };
    rerender(panel());
  });
  expect(screen.getAllByRole("checkbox")).toHaveLength(9);
  expect(screen.getAllByText("Runtime unavailable")).toHaveLength(9);
  const poster = screen.getByRole("button", { name: "View Example 1 poster full size" });
  await user.click(poster);
  poster.focus();
  await user.keyboard("{Enter}");
  expect(openPoster).toHaveBeenNthCalledWith(1, "/broken.png", "Example 1 poster");
  expect(openPoster).toHaveBeenCalledTimes(2);
  expect(facet.changeIdentity).not.toHaveBeenCalled();
  fireEvent.error(screen.getByRole("img", { name: "Example 1 poster" }));
  expect(screen.queryByRole("button", { name: /poster full size/ })).not.toBeInTheDocument();
  expect(screen.getAllByText("No image")).toHaveLength(9);
  const query = screen.getByRole("textbox", { name: "Search query" });
  await user.clear(query);
  await user.type(query, "New Example 2025");
  expect(facet.searchProviders).not.toHaveBeenCalled();
  expect(screen.getByText("Results for “Example”")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "Search providers" }));
  expect(facet.searchProviders).toHaveBeenCalledExactlyOnceWith("New Example 2025");

  const link = screen.getByRole("link", { name: "Open TMDB Example 1 in a new tab" });
  expect(link).toHaveAttribute("href", "https://www.themoviedb.org/tv/1");
  expect(link).toHaveAttribute("target", "_blank");
  link.addEventListener("click", (event) => event.preventDefault());
  fireEvent.click(link, { ctrlKey: true });
  fireEvent(link, new MouseEvent("auxclick", { button: 1, bubbles: true }));
  link.focus();
  fireEvent.keyDown(link, { key: "Enter" });
  expect(facet.changeIdentity).not.toHaveBeenCalled();
  await user.click(screen.getByRole("checkbox", { name: "Select TMDB Example 9 2025, ID 9" }));
  expect(facet.changeIdentity).toHaveBeenCalledExactlyOnceWith({
    IMDBID: 777,
    TVDBID: 0,
    TMDBID: 9,
  });
  const selected = screen.getByRole("checkbox", { name: "Select TMDB Example 9 2025, ID 9" });
  expect(selected).toBeChecked();
  await user.click(screen.getByText("Example 9", { exact: true }));
  expect(selected).not.toBeChecked();
  expect(facet.changeIdentity).toHaveBeenLastCalledWith({ IMDBID: 777, TVDBID: 0, TMDBID: 0 });
  selected.focus();
  await user.keyboard(" ");
  expect(selected).toBeChecked();
  await user.keyboard(" ");
  expect(selected).not.toBeChecked();
  await user.click(selected);
  expect(selected).toBeChecked();
  await user.click(screen.getByRole("checkbox", { name: "Select TMDB Example 8 2025, ID 8" }));
  expect(selected).not.toBeChecked();
  expect(screen.getAllByRole("checkbox", { checked: true })).toHaveLength(1);
  expect(facet.changeIdentity).toHaveBeenLastCalledWith({ IMDBID: 777, TVDBID: 0, TMDBID: 8 });
  facet = {
    ...facet,
    view: {
      ...facet.view,
      preview: { ...facet.view.preview!, Identity: { ...facet.view.preview!.Identity, TMDBID: 8 } },
      intent: { ...facet.view.intent, identity: { IMDBID: 777, TVDBID: 0 } },
    },
  };
  rerender(panel());
  const applied = screen.getByRole("checkbox", { name: "Select TMDB Example 8 2025, ID 8" });
  expect(applied).toBeChecked();
  await user.click(applied);
  expect(applied).not.toBeChecked();
  expect(facet.changeIdentity).toHaveBeenLastCalledWith({ IMDBID: 777, TVDBID: 0, TMDBID: 0 });
  expect(facet.view.preview!.Identity.TMDBID).toBe(8);

  expect(facet.changeMetadata).not.toHaveBeenCalled();
  expect(facet.changeReleaseName).not.toHaveBeenCalled();
  await user.click(screen.getByRole("button", { name: "Refresh metadata" }));
  expect(refresh).toHaveBeenCalledOnce();

  const tmdbTab = screen.getByRole("tab", { name: "TMDB (9)" });
  tmdbTab.focus();
  await user.keyboard("{ArrowRight}");
  expect(screen.getByRole("tab", { name: "IMDb (0)" })).toHaveFocus();
  expect(screen.getByText("Provider search unavailable. Retry the search.")).toBeVisible();
  await user.keyboard("{End}");
  expect(screen.getByRole("tab", { name: "TVDB (1)" })).toHaveFocus();
  expect(screen.getByText("42 min avg / episode")).toBeVisible();
  expect(
    screen.getByRole("link", { name: "Open TVDB Example Series in a new tab" }),
  ).toHaveAttribute("href", "https://thetvdb.com/dereferrer/series/303");
});

it.each([
  [
    "https://image.tmdb.org/t/p/original/example.jpg",
    "https://image.tmdb.org/t/p/w342/example.jpg",
    "https://image.tmdb.org/t/p/original/example.jpg",
  ],
  [
    "https://image.tmdb.org/t/p/w342/example.jpg",
    "https://image.tmdb.org/t/p/w342/example.jpg",
    "https://image.tmdb.org/t/p/original/example.jpg",
  ],
  [
    "https://images.example/poster.jpg?origin=https://image.tmdb.org/t/p/original/example.jpg",
    "https://images.example/poster.jpg?origin=https://image.tmdb.org/t/p/original/example.jpg",
    "https://images.example/poster.jpg?origin=https://image.tmdb.org/t/p/original/example.jpg",
  ],
])("loads a thumbnail separately from the full poster for %s", async (source, thumbnail, full) => {
  const base = readyInputFacet(1);
  const facet: InputFacet = {
    ...base,
    view: {
      ...base.view,
      preview: {
        ...base.view.preview!,
        Diagnostics: [
          {
            Code: "external_identity_candidates",
            Severity: "info",
            Message: "Resolver choices",
            Candidates: [{ ...resolverCandidate, PosterURL: source }],
          },
        ],
      },
    },
  };
  const onPosterOpen = vi.fn();
  render(
    <ProviderCandidates
      facet={facet}
      initialQuery="Example"
      category="MOVIE"
      needsSelection
      loading={false}
      onRefresh={vi.fn()}
      onPosterOpen={onPosterOpen}
    />,
  );
  expect(screen.getByRole("img", { name: "Fallback Example poster" })).toHaveAttribute(
    "src",
    thumbnail,
  );
  expect(onPosterOpen).not.toHaveBeenCalled();
  await userEvent
    .setup()
    .click(screen.getByRole("button", { name: "View Fallback Example poster full size" }));
  expect(onPosterOpen).toHaveBeenCalledExactlyOnceWith(full, "Fallback Example poster");
  expect(facet.changeIdentity).not.toHaveBeenCalled();
});

it("preserves a running provider search when its candidate panel remounts", () => {
  const base = readyInputFacet(1);
  const facet: InputFacet = {
    ...base,
    view: { ...base.view, providerSearch: { status: "running", result: null, error: "" } },
  };
  render(
    <ProviderCandidates
      facet={facet}
      initialQuery="Default query"
      category="TV"
      needsSelection
      loading={false}
      onRefresh={vi.fn()}
      onPosterOpen={vi.fn()}
    />,
  );
  expect(facet.searchProviders).not.toHaveBeenCalled();
  expect(screen.getByRole("button", { name: "Cancel search" })).toBeVisible();
});

it("compares the submitted query with the normalized draft", () => {
  const base = readyInputFacet(1);
  const facet: InputFacet = {
    ...base,
    view: {
      ...base.view,
      providerSearch: {
        status: "ready",
        error: "",
        result: { Query: "Example Series", Category: "tv", Providers: [] },
      },
    },
  };
  render(
    <ProviderCandidates
      facet={facet}
      initialQuery=" Example  Series "
      category="TV"
      needsSelection
      loading={false}
      onRefresh={vi.fn()}
      onPosterOpen={vi.fn()}
    />,
  );
  expect(screen.queryByText(/Query edited/)).not.toBeInTheDocument();
  fireEvent.change(screen.getByRole("textbox", { name: "Search query" }), {
    target: { value: "Another Series" },
  });
  expect(screen.getByText(/Query edited/)).toBeVisible();
});

it("offers folder preservation only when the backend marks the source eligible", () => {
  const base = readyInputFacet(1);
  const facet: InputFacet = {
    ...base,
    view: {
      ...base.view,
      preview: {
        ...base.view.preview!,
        Display: { ...base.view.preview!.Display, CanKeepFolder: true },
      },
      intent: {
        ...base.view.intent,
        policy: { keepFolder: false, keepImages: true, onlyID: false },
      },
    },
  };
  const { rerender } = render(<InputCorrectionEditor facet={facet} />);
  fireEvent.click(screen.getByText("Source options", { exact: true }));
  const checkbox = screen.getByRole("checkbox", { name: "Keep source folder" });
  expect(checkbox).not.toBeChecked();
  expect(checkbox).toHaveAccessibleDescription(
    "Keep this movie or episode inside its source folder; extra files are not included. This does not rename or move the source files.",
  );
  fireEvent.click(checkbox);
  expect(facet.changePreparationPolicy).toHaveBeenLastCalledWith({
    keepFolder: true,
    keepImages: true,
    onlyID: false,
  });

  for (const CanKeepFolder of [false, undefined]) {
    rerender(
      <InputCorrectionEditor
        facet={{
          ...facet,
          view: {
            ...facet.view,
            preview: {
              ...facet.view.preview!,
              Display: { ...facet.view.preview!.Display, CanKeepFolder },
            },
          },
        }}
      />,
    );
    expect(screen.queryByRole("checkbox", { name: "Keep source folder" })).not.toBeInTheDocument();
  }
});

it("keeps aggregate language corrections independent", () => {
  const base = readyInputFacet(1);
  const metadata = {
    AudioLanguages: ["French", "Example Dialect"],
    SubtitleLanguages: ["Japanese"],
    Genres: ["Drama"],
  };
  const facet: InputFacet = {
    ...base,
    view: {
      ...base.view,
      release: preparedRelease(),
      intent: { ...base.view.intent, metadata },
    },
  };
  render(<InputCorrectionEditor facet={facet} />);
  expect(screen.getByRole("button", { name: "Audio languages" })).toHaveTextContent(
    "French, Example Dialect",
  );
  expect(screen.getByRole("button", { name: "Subtitle languages" })).toHaveTextContent("Japanese");
  fireEvent.click(screen.getByRole("button", { name: "Audio languages" }));
  expect(screen.getByRole("checkbox", { name: "Example Dialect" })).toBeChecked();
  fireEvent.click(screen.getByRole("checkbox", { name: "French" }));
  expect(facet.changeMetadata).toHaveBeenLastCalledWith({
    ...metadata,
    AudioLanguages: ["Example Dialect"],
  });
  fireEvent.click(screen.getByRole("button", { name: "Subtitle languages" }));
  fireEvent.click(screen.getByRole("button", { name: "Clear Subtitle languages" }));
  expect(facet.changeMetadata).toHaveBeenLastCalledWith({ ...metadata, SubtitleLanguages: [] });
});

it("shows the used tracker source ID while preserving an edited or cleared draft", () => {
  const base = inputFacet();
  const facet: InputFacet = {
    ...base,
    view: {
      ...base.view,
      selectedTrackers: ["AITHER", "PTP"],
      trackerData: [
        {
          Tracker: "AITHER",
          TrackerID: "123",
          TorrentURL: "",
          InfoHash: "",
          TMDBID: 0,
          IMDBID: 0,
          TVDBID: 0,
          MALID: 0,
          Category: "movie",
          Description: "",
          DescriptionHTML: "",
          ImageURLs: [],
          Filename: "",
          Matched: true,
          UpdatedAt: "",
        },
      ],
    },
  };
  const { rerender } = render(<InputCorrectionEditor facet={facet} />);
  expect(screen.getByLabelText("AITHER source ID")).toHaveValue("123");
  expect(screen.getByLabelText("PTP source ID")).toHaveValue("");
  expect(facet.changeTrackerSourceID).not.toHaveBeenCalled();
  for (const value of ["456", ""]) {
    rerender(
      <InputCorrectionEditor
        facet={{
          ...facet,
          view: {
            ...facet.view,
            intent: { ...facet.view.intent, trackerSourceIDs: { AITHER: value } },
          },
        }}
      />,
    );
    expect(screen.getByLabelText("AITHER source ID")).toHaveValue(value);
  }
});

const inputFacet = (): InputFacet => ({
  view: {
    sourceDraft: "C:\\media\\Example.mkv",
    sourceLookupURL: "",
    selectedSource: "",
    status: "idle",
    error: "",
    failure: null,
    activeInput: {
      state: "empty",
      revision: 0,
      inputID: "",
      sourceVersion: "",
      recoveryWorkflowIDs: [],
    },
    providerSearch: { status: "idle", result: null, error: "" },
    sourceVerification: null,
    preparationDirty: false,
    correctionDirty: false,
    intent: {
      sourceLookupURL: "",
      identity: {},
      metadata: {},
      releaseName: {},
      playlist: { Set: false, Selected: [], UseAll: false },
      trackerSourceIDs: {},
      policy: { keepFolder: false, keepImages: false, onlyID: false },
      search: { skip: false, client: "" },
    },
    corrections: null,
    correctionReview: null,
    valueFields: [],
    resetFields: [],
    confirmFields: [],
    trackerInputAnswers: {},
    selectedTrackers: [],
    preview: null,
    release: null,
    readiness: null,
    trackerData: [],
    source: { discCount: 0, discType: "" },
    playlist: {
      status: "idle",
      required: false,
      candidates: [],
      selected: [],
      useAll: false,
      error: "",
    },
  },
  searchProviders: vi.fn(async () => undefined),
  cancelProviderSearch: vi.fn(),
  updateSourceDraft: vi.fn(),
  selectSource: vi.fn(),
  reviewPlaylists: vi.fn(),
  changeSourceLookupURL: vi.fn(),
  changeIdentity: vi.fn(),
  changeMetadata: vi.fn(),
  changeReleaseName: vi.fn(),
  resetCorrection: vi.fn(),
  confirmCorrection: vi.fn(),
  changeTrackerInputAnswer: vi.fn(),
  changeTrackerSourceID: vi.fn(),
  changePreparationPolicy: vi.fn(),
  changeClientSearch: vi.fn(),
  chooseTrackers: vi.fn(),
  choosePlaylists: vi.fn(),
  confirmPlaylists: vi.fn(async () => true),
  cancelPlaylistSelection: vi.fn(),
  cancelPreparation: vi.fn(),
  prepareSource: vi.fn(async () => true),
  openSource: vi.fn(async () => true),
  recoverLegacyWorkflow: vi.fn(async () => true),
  close: vi.fn(async () => true),
  resetSource: vi.fn(async () => true),
  prepare: vi.fn(async () => true),
  reset: vi.fn(async () => true),
  confirmBDMVRescan: vi.fn(async () => true),
  selectCandidate: vi.fn(async () => true),
  fetchCandidateDetails: vi.fn(async () => true),
  cancelCandidateDetails: vi.fn(async () => true),
  setCandidateSelection: vi.fn(async () => true),
});

it("shows an unanswered required tracker choice and preserves a saved unknown answer", () => {
  const base = inputFacet();
  const readiness = {
    schemas: [
      {
        Tracker: "ANT",
        Fields: [
          {
            Key: "type",
            Label: "Type",
            Kind: "select",
            Options: ["Feature Film", "Short Film"],
            Value: "",
            Placeholder: "Select type",
            Help: "",
            Required: true,
          },
        ],
      },
    ],
  } as unknown as NonNullable<InputFacet["view"]["readiness"]>;
  const facet: InputFacet = { ...base, view: { ...base.view, readiness } };
  const { rerender } = render(<InputCorrectionEditor facet={facet} />);
  fireEvent.click(screen.getByText("Tracker Input", { exact: true }));

  const choice = screen.getByRole("combobox", { name: "ANT Type" });
  expect(choice).toHaveValue("");
  expect(within(choice).getByRole("option", { name: "Select type" })).toBeInTheDocument();
  fireEvent.change(choice, { target: { value: "Feature Film" } });
  expect(facet.changeTrackerInputAnswer).toHaveBeenCalledWith("ANT", "type", "Feature Film");

  rerender(
    <InputCorrectionEditor
      facet={{
        ...facet,
        view: { ...facet.view, trackerInputAnswers: { ANT: { type: "Legacy" } } },
      }}
    />,
  );
  expect(choice).toHaveValue("Legacy");
  expect(within(choice).getByRole("option", { name: "Legacy (saved)" })).toBeInTheDocument();
});

const inputPageProps = () => ({
  sourcePathHistory: [],
  handleBrowseFile: vi.fn(),
  handleBrowseFolder: vi.fn(),
  trackerUploadItems: [],
  showExternalIDInputUI: false,
  setLightboxImage: vi.fn(),
  setLightboxAlt: vi.fn(),
  trackerIconSrcByName: {},
});

const providerSummary = (title: string): ProviderDisplaySummary => ({
  Title: title,
  OriginalTitle: "",
  Year: 2026,
  Overview: `${title} overview`,
  PosterURL: "",
  BackdropURL: "",
  Category: "movie",
  Date: "",
  EndDate: "",
  OriginalLanguage: "en",
  MediaType: "movie",
  RuntimeMinutes: 0,
  Genres: "",
  Keywords: "",
  TrailerURL: "",
  Rating: 0,
  RatingCount: 0,
  Country: "",
});

const providerDisplays = (generation: number): ProviderDisplay[] => [
  {
    Provider: "imdb",
    ID: 1_234_567,
    DisplayID: "tt1234567",
    URL: "",
    Provenance: "resolver",
    SummaryAvailable: true,
    Summary: providerSummary(`IMDB generation ${generation}`),
    Details: { IMDB: { SpokenLanguages: ["French", "German"] } as IMDBMetadata },
  },
  {
    Provider: "tmdb",
    ID: 101,
    DisplayID: "101",
    URL: "",
    Provenance: "resolver",
    SummaryAvailable: true,
    Summary: providerSummary(`TMDB generation ${generation}`),
    Details: { TMDB: { SpokenLanguages: ["en", "ja"] } as TMDBMetadata },
  },
];

const metadataPreview = (generation: number): MetadataPreview => {
  const sourcePath = "C:\\media\\Example.mkv";
  return {
    SourcePath: sourcePath,
    TrackerName: "",
    ReleaseName: "Example.Release.2026.1080p-GRP",
    ReleaseNameOverrides: {},
    Release: { SourcePath: sourcePath, Generation: generation },
    Identity: {
      ...emptyExternalIdentity(sourcePath),
      Generation: generation,
      TMDBID: 101,
      IMDBID: 1_234_567,
      Category: "movie",
      Provenance: { TMDB: "resolver", IMDB: "resolver" },
    },
    Display: {
      ReleaseName: "Example.Release.2026.1080p-GRP",
      Providers: providerDisplays(generation),
    },
    Bluray: null,
    Diagnostics: [],
    TrackerData: [],
    TrackerRuleFailures: {},
  };
};

const readyInputFacet = (generation: number): InputFacet => {
  const base = inputFacet();
  return {
    ...base,
    view: {
      ...base.view,
      selectedSource: "C:\\media\\Example.mkv",
      status: "ready",
      preview: metadataPreview(generation),
    },
  };
};

const preparedRelease = () =>
  ({
    Identity: {
      ...emptyExternalIdentity("C:\\media\\Example.mkv"),
      TMDBID: 101,
      IMDBID: 1_234_567,
      MALID: 51,
      Category: "movie",
    },
    Naming: {
      Type: "encode",
      Source: "BluRay",
      Resolution: "1080p",
      Tag: "GRP",
      Year: 2026,
      Region: "A",
      Title: "Automatic Title",
      AlternateTitle: "Automatic AKA",
      OriginalTitle: "Automatic Original Title",
      Genres: ["Drama"],
      Personal: false,
    },
    Episode: {
      SeasonLabel: "S01",
      EpisodeLabel: "E02",
      Title: "Example Episode",
      DailyDate: "2026-09-09",
    },
    Media: {
      Type: "encode",
      Source: "BluRay",
      Service: "Example Service",
      Edition: "Director's Cut",
      Region: "A",
      Distributor: "Example Distributor",
      OriginalLanguage: "Japanese",
      AudioLanguages: ["Japanese"],
      SubtitleLanguages: ["English"],
      HardcodedSubtitleLanguages: [],
      Commentary: false,
      WebDV: false,
      StreamOptimized: 0,
      Anime: false,
      HardcodedSubs: false,
      TrackCoverageComplete: false,
      Tracks: [
        {
          ID: "audio:resource-1:1",
          Kind: "audio",
          ResourceID: "resource-1",
          ManifestFingerprint: "a".repeat(64),
          NativeID: "1",
          Ordinal: 1,
          DetectedLanguages: ["Japanese"],
          Languages: ["Japanese"],
          LanguageProvenance: "automatic",
          Default: true,
          Commentary: false,
        },
        {
          ID: "subtitle:resource-1:2",
          Kind: "subtitle",
          ResourceID: "resource-1",
          ManifestFingerprint: "a".repeat(64),
          NativeID: "2",
          Ordinal: 1,
          DetectedLanguages: ["English"],
          Languages: ["English"],
          LanguageProvenance: "automatic",
          Default: true,
          Commentary: false,
        },
      ],
    },
  }) as unknown as NonNullable<InputFacet["view"]["release"]>;

describe("InputPage", () => {
  it("renders supplied pack coverage without a preview and updates with the release", () => {
    const facet = readyInputFacet(1);
    facet.view.preview!.ReleaseName = "";
    facet.view.preview!.Identity = emptyExternalIdentity("Example.mkv");
    const release = preparedRelease();
    release.Episode.Pack = true;
    release.Episode.Coverage = { Part: "Part.1", Episodes: [1, 2, 3], Status: "complete" };
    const { rerender } = render(
      <InputPage facet={{ ...facet, view: { ...facet.view, release } }} {...inputPageProps()} />,
    );
    expect(screen.getByText("Part.1")).toBeVisible();
    expect(screen.getByText(/Known episodes: 1, 2, 3/)).toHaveTextContent(
      "Season completeness is unverified.",
    );
    const refreshed = preparedRelease();
    refreshed.Episode.Pack = true;
    refreshed.Episode.Coverage = { Part: "Part.2", Episodes: [], Status: "unavailable" };
    rerender(
      <InputPage
        facet={{ ...facet, view: { ...facet.view, release: refreshed } }}
        {...inputPageProps()}
      />,
    );
    expect(screen.queryByText("Part.1")).not.toBeInTheDocument();
    expect(screen.getByText("Part.2")).toBeVisible();
    expect(screen.getByText(/Episode membership unknown/)).toBeVisible();
    refreshed.Episode.Coverage = { Part: "Part.2", Episodes: [9], Status: "contradictory" };
    rerender(
      <InputPage
        facet={{ ...facet, view: { ...facet.view, release: refreshed } }}
        {...inputPageProps()}
      />,
    );
    expect(screen.getByText(/Conflicting source evidence needs review/)).toBeVisible();
    refreshed.Episode.Coverage = {
      Part: "",
      Episodes: [1, 2],
      Status: "partial",
      CompleteSeason: true,
    };
    rerender(
      <InputPage
        facet={{ ...facet, view: { ...facet.view, release: refreshed } }}
        {...inputPageProps()}
      />,
    );
    expect(screen.getByText(/Known episodes: 1, 2/)).toHaveTextContent(
      "Some included episodes may remain unidentified. Source is marked as a complete season.",
    );
    expect(screen.queryByText(/Season completeness is unverified/)).not.toBeInTheDocument();
  });

  it("honors applied primary-provider clears and keeps search available", () => {
    for (const provider of ["TMDB", "IMDB"] as const) {
      const facet = readyInputFacet(1);
      facet.view.preview!.Identity[`${provider}ID`] = 0;
      facet.view.preview!.Identity.Overrides[provider] = "clear";
      const { rerender, unmount } = render(
        <InputPage facet={facet} {...inputPageProps()} showExternalIDInputUI />,
      );
      expect(screen.queryByText("External ID candidates")).not.toBeInTheDocument();
      expect(screen.getByText("Search provider titles", { exact: true })).toBeInTheDocument();
      expect(facet.searchProviders).not.toHaveBeenCalled();
      facet.view.preview!.Release.Generation += 1;
      rerender(<InputPage facet={facet} {...inputPageProps()} showExternalIDInputUI />);
      expect(facet.searchProviders).not.toHaveBeenCalled();
      delete facet.view.preview!.Identity.Overrides[provider];
      facet.view.preview!.Release.Generation += 1;
      rerender(<InputPage facet={facet} {...inputPageProps()} showExternalIDInputUI />);
      expect(screen.getByText("External ID candidates")).toBeVisible();
      expect(facet.searchProviders).toHaveBeenCalledOnce();
      unmount();
    }
  });

  it("requires a known category before searching providers", () => {
    const facet = readyInputFacet(1);
    facet.view.preview!.Identity.Category = "";
    render(<InputPage facet={facet} {...inputPageProps()} showExternalIDInputUI />);
    fireEvent.click(screen.getByText("Search provider titles", { exact: true }));
    expect(screen.getByRole("button", { name: "Search providers" })).toBeDisabled();
    expect(screen.getByText(/Choose Movie or TV under Edit Release Details/)).toBeVisible();
    expect(facet.searchProviders).not.toHaveBeenCalled();
  });

  it("shows source-season evidence after metadata fetch and clears it with the next preview", () => {
    const facet = readyInputFacet(1);
    const message =
      'Multiple seasons detected: S00, S01. Trackers that do not allow multiple seasons may reject this release during duplicate checking.\nAdditional season file: "Example.Series.S00E01.mkv" — S00';
    facet.view.preview!.Diagnostics = [
      { Code: "multiple_source_seasons", Severity: "warning", Message: message, Candidates: [] },
    ];
    const { rerender } = render(<InputPage facet={facet} {...inputPageProps()} />);
    const warning = screen.getByText(/Multiple seasons detected/);
    expect(warning.textContent).toBe(message);
    rerender(<InputPage facet={readyInputFacet(2)} {...inputPageProps()} />);
    expect(screen.queryByText(/Multiple seasons detected/)).not.toBeInTheDocument();
  });

  it("links the IMDb edition warning only for the current preview", () => {
    const facet = readyInputFacet(1);
    const title = "https://www.imdb.com/title/tt1234567";
    facet.view.preview!.Diagnostics = [
      {
        Code: "imdb_edition_mismatch",
        Severity: "warning",
        Message: `Selected edition Extended differs from IMDb's Director's Cut.\n${title}/technical/\n${title}/alternateversions/`,
        Candidates: [],
      },
    ];
    const { rerender } = render(<InputPage facet={facet} {...inputPageProps()} />);
    expect(screen.getByText(/Selected edition Extended differs/)).toBeVisible();
    expect(screen.getByRole("link", { name: "IMDb technical specifications" })).toHaveAttribute(
      "href",
      `${title}/technical/`,
    );
    expect(screen.getByRole("link", { name: "IMDb alternate versions" })).toHaveAttribute(
      "href",
      `${title}/alternateversions/`,
    );
    rerender(<InputPage facet={readyInputFacet(2)} {...inputPageProps()} />);
    expect(
      screen.queryByRole("link", { name: "IMDb technical specifications" }),
    ).not.toBeInTheDocument();
  });

  it("shows source MediaInfo and clears it with the next preview", () => {
    const base = readyInputFacet(1);
    const preview = base.view.preview!;
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        preview: {
          ...preview,
          Display: {
            ...preview.Display,
            MediaInfoHTML:
              '<div class="mediainfo-preview"><section class="mediainfo"><h3>General</h3><p>Matroska</p></section></div>',
          },
        },
      },
    };
    const { rerender } = render(<InputPage facet={facet} {...inputPageProps()} />);
    const summary = screen.getByText("MediaInfo Preview");
    const panel = summary.closest("details");
    expect(panel).not.toBeNull();
    expect(panel).not.toHaveAttribute("open");
    fireEvent.click(summary);
    expect(panel).toHaveAttribute("open");
    expect(screen.getByText("Matroska")).toBeVisible();

    rerender(<InputPage facet={base} {...inputPageProps()} />);
    expect(screen.getByText("No MediaInfo report is available for this source.")).toBeVisible();

    const unnamed: InputFacet = {
      ...facet,
      view: {
        ...facet.view,
        preview: {
          ...facet.view.preview!,
          ReleaseName: "",
          Identity: emptyExternalIdentity(),
          Display: {
            ReleaseName: "",
            Providers: [],
            MediaInfoHTML: facet.view.preview!.Display.MediaInfoHTML,
          },
        },
      },
    };
    rerender(<InputPage facet={unnamed} {...inputPageProps()} />);
    expect(screen.getByText("MediaInfo Preview")).toBeVisible();
    expect(screen.getByText("Matroska")).toBeVisible();
  });

  it("lists prepared client torrents with the pinned torrent and its save location", () => {
    const base = readyInputFacet(1);
    const { rerender } = render(<InputPage facet={base} {...inputPageProps()} />);
    expect(screen.queryByText("Client torrents")).toBeNull();
    const preview = base.view.preview!;
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        preview: {
          ...preview,
          Display: {
            ...preview.Display,
            clientTorrents: {
              groups: [
                {
                  status: "matched",
                  reusable: true,
                  torrents: [
                    {
                      client: "One",
                      infoHash: "good",
                      name: "Example.Release",
                      savePath: "/data/a",
                      pieceLength: 16777216,
                      dataLink: "hardlink",
                      reusable: true,
                      selected: true,
                    },
                  ],
                },
                {
                  status: "matched",
                  torrents: [
                    {
                      client: "One",
                      infoHash: "renamed",
                      name: "Example.Release.DD5.1-GRP.mkv",
                      savePath: "/data/cross-seed",
                      pieceLength: 524288,
                      dataLink: "symlink",
                      reuseIssue:
                        'file name differs (selected → torrent): "Release 2026" → "Release.2026", the torrent has "." where the selected name has a space',
                    },
                  ],
                },
                {
                  status: "mismatched",
                  differences: [{ path: "Example.Release.mkv", localBytes: 10, torrentBytes: 14 }],
                  torrents: [{ client: "Two", infoHash: "different", name: "Example.Release" }],
                },
              ],
            },
          },
        },
      },
    };
    rerender(<InputPage facet={facet} {...inputPageProps()} />);
    const summary = screen.getByText(
      (_, element) =>
        element?.tagName === "SUMMARY" &&
        element.textContent?.startsWith("Client torrents") === true,
    );
    // The flagged summary also tells assistive technology why it is outlined.
    expect(summary).toHaveTextContent("Client torrents (includes torrents that cannot be used)");
    fireEvent.click(summary);
    const reusable = screen.getByRole("region", { name: "Matches the selected files — reusable" });
    expect(within(reusable).getByText(/pinned for upload/)).toBeVisible();
    expect(within(reusable).getByText(/\/data\/a/)).toBeVisible();
    expect(
      within(reusable).getByText("Piece 16 MiB · Hardlink of the selected source"),
    ).toBeVisible();
    const notReusable = screen.getByRole("region", {
      name: "Matches the selected files — not reusable",
    });
    expect(within(notReusable).getByText(/\/data\/cross-seed/)).toBeVisible();
    expect(
      within(notReusable).getByText("Piece 0.5 MiB · Symlink to the selected source"),
    ).toBeVisible();
    expect(
      within(notReusable).getByText(
        /^Not reusable: file name differs .*"Release 2026" → "Release\.2026"/,
      ),
    ).toBeVisible();
    const mismatched = screen.getByRole("region", { name: "Different file sizes" });
    expect(within(mismatched).getByText(/local 10 B; torrent 14 B/)).toBeVisible();
    expect(screen.queryByRole("radio")).toBeNull();
  });

  it("shows an incomplete client search warning when there are no torrent groups", () => {
    const base = readyInputFacet(1);
    const preview = base.view.preview!;
    const facet = {
      ...base,
      view: {
        ...base.view,
        preview: {
          ...preview,
          Display: {
            ...preview.Display,
            clientTorrents: { groups: [], searchIncomplete: true },
          },
        },
      },
    };
    render(<InputPage facet={facet} {...inputPageProps()} />);
    expect(screen.getByText("Some clients or torrents could not be checked.")).toBeVisible();
    expect(screen.queryByText(/includes torrents that cannot be used/)).toBeNull();
  });

  it("shows the prepared BDInfo summary instead of MediaInfo for Blu-ray discs", () => {
    const base = readyInputFacet(1);
    const summary = "Disc Title: Example Movie\nPlaylist: 00001.MPLS\nVideo: <script>HEVC</script>";
    const release = preparedRelease();
    release.Disc = {
      Type: "BDMV",
      Summary: summary,
      DurationSeconds: 0,
      PlaylistCount: 1,
      DVDVOBSet: "",
    };
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        source: { discCount: 1, discType: "BDMV" },
        release,
        preview: {
          ...base.view.preview!,
          Display: {
            ...base.view.preview!.Display,
            MediaInfoHTML: "<p>MediaInfo should be hidden</p>",
          },
        },
      },
    };
    const { rerender, container } = render(<InputPage facet={facet} {...inputPageProps()} />);
    const heading = screen.getByText("BDInfo Preview");
    expect(heading.closest("details")).not.toHaveAttribute("open");
    fireEvent.click(heading);
    expect(screen.getByText(/Disc Title: Example Movie/).textContent).toBe(summary);
    expect(container.querySelector("script")).toBeNull();
    expect(screen.queryByText("MediaInfo should be hidden")).toBeNull();

    rerender(
      <InputPage
        facet={{
          ...facet,
          view: { ...facet.view, release: { ...release, Disc: { ...release.Disc, Summary: "" } } },
        }}
        {...inputPageProps()}
      />,
    );
    expect(screen.getByText("No BDInfo summary is available for this source.")).toBeVisible();
  });

  it.each([
    { faviconOnly: false, useFavicons: true, visibleName: true },
    { faviconOnly: true, useFavicons: true, visibleName: false },
    { faviconOnly: true, useFavicons: false, visibleName: true },
  ])(
    "keeps tracker choices named with faviconOnly=$faviconOnly and useFavicons=$useFavicons",
    ({ faviconOnly, useFavicons, visibleName }) => {
      const base = readyInputFacet(1);
      const facet: InputFacet = {
        ...base,
        view: { ...base.view, selectedTrackers: ["HDS"] },
      };
      render(
        <InputPage
          facet={facet}
          {...inputPageProps()}
          trackerUploadItems={[{ name: "HDS", config: {} }]}
          faviconOnly={faviconOnly}
          useFavicons={useFavicons}
        />,
      );
      fireEvent.click(screen.getByText(/Select Trackers/));
      const choice = screen.getByRole("checkbox", { name: "HDS" });
      expect(choice).toHaveAttribute("aria-checked", "true");
      const labels = choice.querySelectorAll("span.flex");
      const label = labels[labels.length - 1];
      expect(label).not.toBeNull();
      expect(
        [...(label?.childNodes ?? [])].some(
          (node) => node.nodeType === Node.TEXT_NODE && node.textContent?.trim() === "HDS",
        ),
      ).toBe(visibleName);
    },
  );
  it("offers Blu-ray rescan confirmation only for a confirmation-required failure", () => {
    const base = inputFacet();
    const unknownOutcomeFacet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        status: "error",
        error: "The prior submission outcome is unknown.",
        failure: {
          Code: "unknown_submission_outcome",
          Operation: "upload_execute",
          Message: "The prior submission outcome is unknown.",
          Recovery: "confirm",
        },
      },
    };
    const { rerender } = render(<InputPage facet={unknownOutcomeFacet} {...inputPageProps()} />);

    expect(screen.getByText("The prior submission outcome is unknown.")).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Confirm Blu-ray rescan" }),
    ).not.toBeInTheDocument();

    const confirmationFacet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        status: "error",
        error: "Confirm a full Blu-ray rescan.",
        failure: {
          Code: "confirmation_required",
          Operation: "preparation",
          Message: "Confirm a full Blu-ray rescan.",
          Recovery: "confirm",
        },
      },
    };
    rerender(<InputPage facet={confirmationFacet} {...inputPageProps()} />);

    fireEvent.click(screen.getByRole("button", { name: "Confirm Blu-ray rescan" }));
    expect(confirmationFacet.confirmBDMVRescan).toHaveBeenCalledOnce();
  });

  it("shows correlated source verification bytes and cancels the active preparation", () => {
    const base = inputFacet();
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        status: "running",
        sourceVerification: {
          correlationID: "prepare-1",
          completedBytes: 512,
          totalBytes: 1024,
          message: "Verifying source content.",
          status: "running",
        },
      },
    };
    render(<InputPage facet={facet} {...inputPageProps()} />);

    expect(screen.getByText("512 of 1,024 bytes verified")).toBeInTheDocument();
    expect(screen.getByLabelText("Source verification progress")).toHaveValue(512);
    fireEvent.click(screen.getByRole("button", { name: "Cancel verification" }));
    expect(facet.cancelPreparation).toHaveBeenCalledOnce();
  });

  it("offers owner-scoped legacy workflow recovery without preparing a source", () => {
    const base = inputFacet();
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        activeInput: {
          ...base.view.activeInput,
          recoveryWorkflowIDs: ["workflow-legacy"],
        },
      },
    };
    render(<InputPage facet={facet} {...inputPageProps()} />);

    fireEvent.click(screen.getByRole("button", { name: "Recover workflow workflow-legacy" }));
    expect(facet.recoverLegacyWorkflow).toHaveBeenCalledWith("workflow-legacy");
    expect(facet.prepareSource).not.toHaveBeenCalled();
  });

  it("keeps typing as a draft and uses explicit preparation intent", () => {
    const facet = inputFacet();
    render(
      <InputPage
        facet={facet}
        sourcePathHistory={[]}
        handleBrowseFile={vi.fn()}
        handleBrowseFolder={vi.fn()}
        trackerUploadItems={[]}
        showExternalIDInputUI={false}
        setLightboxImage={vi.fn()}
        setLightboxAlt={vi.fn()}
        trackerIconSrcByName={{}}
      />,
    );
    fireEvent.change(screen.getByLabelText("Source path"), {
      target: { value: "C:\\media\\Other.mkv" },
    });
    expect(facet.updateSourceDraft).toHaveBeenCalledWith("C:\\media\\Other.mkv");
    fireEvent.click(screen.getByRole("button", { name: "Fetch metadata" }));
    expect(facet.prepareSource).toHaveBeenCalledWith("C:\\media\\Example.mkv", facet.view.intent);
  });

  it("does not carry correction intent when fetching a different source", () => {
    const base = readyInputFacet(1);
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        sourceDraft: "C:\\media\\Different.mkv",
        intent: {
          ...base.view.intent,
          metadata: { Title: "Previous title" },
          trackerSourceIDs: { AITHER: "123" },
          policy: { keepFolder: true, keepImages: true, onlyID: true },
        },
      },
    };
    render(
      <InputPage
        facet={facet}
        sourcePathHistory={[]}
        handleBrowseFile={vi.fn()}
        handleBrowseFolder={vi.fn()}
        trackerUploadItems={[]}
        showExternalIDInputUI={false}
        setLightboxImage={vi.fn()}
        setLightboxAlt={vi.fn()}
        trackerIconSrcByName={{}}
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: "Refresh metadata" }));
    expect(facet.prepareSource).toHaveBeenCalledWith("C:\\media\\Different.mkv", {
      sourceLookupURL: "",
      identity: {},
      metadata: {},
      releaseName: {},
      playlist: { Set: false, Selected: [], UseAll: false },
      trackerSourceIDs: {},
      policy: { keepFolder: false, keepImages: false, onlyID: false },
      search: { skip: false, client: "" },
    });
  });

  it("renders BDMV playlist intent and confirms through the input facet", () => {
    const base = inputFacet();
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        playlist: {
          status: "awaiting_selection",
          required: true,
          candidates: [
            {
              id: "disc-one:00001.mpls",
              discId: "disc-one",
              discName: "Disc 1",
              file: "00001.mpls",
              duration: 120,
              items: [],
              score: 1,
              edition: "",
            },
          ],
          selected: [],
          useAll: false,
          error: "",
        },
      },
    };
    render(
      <InputPage
        facet={facet}
        sourcePathHistory={[]}
        handleBrowseFile={vi.fn()}
        handleBrowseFolder={vi.fn()}
        trackerUploadItems={[]}
        showExternalIDInputUI={false}
        setLightboxImage={vi.fn()}
        setLightboxAlt={vi.fn()}
        trackerIconSrcByName={{}}
      />,
    );

    fireEvent.click(screen.getByLabelText("00001.mpls"));
    expect(facet.choosePlaylists).toHaveBeenCalledWith(["disc-one:00001.mpls"], false);

    const selectedFacet: InputFacet = {
      ...facet,
      view: {
        ...facet.view,
        selectedSource: "",
        sourceDraft: "C:\\media\\Synthetic Disc A",
        playlist: { ...facet.view.playlist, selected: ["disc-one:00001.mpls"] },
      },
    };
    cleanup();
    const { rerender } = render(
      <InputPage
        facet={selectedFacet}
        sourcePathHistory={[]}
        handleBrowseFile={vi.fn()}
        handleBrowseFolder={vi.fn()}
        trackerUploadItems={[]}
        showExternalIDInputUI={false}
        setLightboxImage={vi.fn()}
        setLightboxAlt={vi.fn()}
        trackerIconSrcByName={{}}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Confirm Selection" }));
    expect(facet.confirmPlaylists).toHaveBeenCalledOnce();
    expect(facet.confirmPlaylists).toHaveBeenLastCalledWith(false);
    fireEvent.click(screen.getByLabelText("Check for HDR metadata in the selected playlists"));
    rerender(
      <InputPage
        facet={{
          ...selectedFacet,
          view: { ...selectedFacet.view, sourceDraft: "C:\\media\\Synthetic Disc B" },
        }}
        sourcePathHistory={[]}
        handleBrowseFile={vi.fn()}
        handleBrowseFolder={vi.fn()}
        trackerUploadItems={[]}
        showExternalIDInputUI={false}
        setLightboxImage={vi.fn()}
        setLightboxAlt={vi.fn()}
        trackerIconSrcByName={{}}
      />,
    );
    expect(
      screen.getByLabelText("Check for HDR metadata in the selected playlists"),
    ).not.toBeChecked();
    fireEvent.click(screen.getByLabelText("Check for HDR metadata in the selected playlists"));
    fireEvent.click(screen.getByRole("button", { name: "Confirm Selection" }));
    expect(facet.confirmPlaylists).toHaveBeenLastCalledWith(true);
    expect(
      screen.getByLabelText("Check for HDR metadata in the selected playlists"),
    ).not.toBeChecked();
  });

  it("groups duplicate playlist names and selects opaque IDs for every disc", () => {
    const base = inputFacet();
    const candidates = [
      {
        id: "disc:00001.mpls",
        discId: "disc-one",
        discName: "Disc 1",
        file: "00001.mpls",
        duration: 120,
        items: [],
        score: 2,
        edition: "",
      },
      {
        id: "disc/00001.mpls",
        discId: "disc-two",
        discName: "Disc 2",
        file: "00001.mpls",
        duration: 110,
        items: [],
        score: 1,
        edition: "",
      },
    ];
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        source: { discCount: 2, discType: "BDMV" },
        playlist: {
          status: "awaiting_selection",
          required: true,
          candidates,
          selected: [candidates[0].id],
          useAll: false,
          error: "",
        },
      },
    };
    render(
      <InputPage
        facet={facet}
        sourcePathHistory={[]}
        handleBrowseFile={vi.fn()}
        handleBrowseFolder={vi.fn()}
        trackerUploadItems={[]}
        showExternalIDInputUI={false}
        setLightboxImage={vi.fn()}
        setLightboxAlt={vi.fn()}
        trackerIconSrcByName={{}}
      />,
    );

    expect(screen.getByRole("heading", { name: "Disc 1" })).toBeVisible();
    expect(screen.getByRole("heading", { name: "Disc 2" })).toBeVisible();
    expect(screen.getByText("Prepared source: 2 BDMV discs")).toBeVisible();
    expect(screen.getByRole("button", { name: "Confirm Selection" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Auto-Select Best Per Disc" }));
    expect(facet.choosePlaylists).toHaveBeenCalledWith(
      ["disc:00001.mpls", "disc/00001.mpls"],
      false,
    );
    const playlistSection = screen
      .getByRole("heading", { name: "Select BDMV Playlists" })
      .closest("section");
    if (!playlistSection) throw new Error("playlist section missing");
    const checkboxIDs = within(playlistSection)
      .getAllByRole("checkbox")
      .map((checkbox) => checkbox.getAttribute("id"));
    expect(new Set(checkboxIDs).size).toBe(checkboxIDs.length);
  });

  it("selects the highest-priority metadata source for each prepared generation", () => {
    const firstFacet = readyInputFacet(1);
    const pageProps = {
      sourcePathHistory: [],
      handleBrowseFile: vi.fn(),
      handleBrowseFolder: vi.fn(),
      trackerUploadItems: [],
      showExternalIDInputUI: false,
      setLightboxImage: vi.fn(),
      setLightboxAlt: vi.fn(),
      trackerIconSrcByName: {},
    };
    const { rerender } = render(<InputPage facet={firstFacet} {...pageProps} />);

    expect(screen.getByRole("button", { name: /^TMDB/ })).toHaveClass("active");
    expect(screen.getByText("TMDB generation 1")).toBeVisible();
    expect(screen.getByText("Spoken languages")).toBeVisible();
    expect(screen.getByText("en, ja")).toBeVisible();
    expect(screen.queryByText("French, German")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /^IMDB/ }));
    expect(screen.getByRole("button", { name: /^IMDB/ })).toHaveClass("active");
    expect(screen.getByText("IMDB generation 1")).toBeVisible();
    expect(screen.getByText("French, German")).toBeVisible();
    expect(screen.queryByText("en, ja")).not.toBeInTheDocument();

    rerender(<InputPage facet={readyInputFacet(2)} {...pageProps} />);
    expect(screen.getByRole("button", { name: /^TMDB/ })).toHaveClass("active");
    expect(screen.getByText("TMDB generation 2")).toBeVisible();
  });

  it("preserves the selected TVDB display language when provider data refreshes", () => {
    const base = readyInputFacet(1);
    const preview = base.view.preview!;
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        preview: {
          ...preview,
          Identity: { ...preview.Identity, TVDBID: 77 },
          Display: {
            ...preview.Display,
            Providers: [
              {
                Provider: "tvdb",
                ID: 77,
                DisplayID: "77",
                URL: "",
                Provenance: "resolver",
                SummaryAvailable: true,
                Summary: providerSummary("Original title"),
                Details: {
                  TVDB: {
                    Name: "Original title",
                    NameEnglish: "English title",
                    OriginalLanguage: "ja",
                    HasEnglish: true,
                  } as TVDBMetadata,
                },
              },
            ],
          },
        },
      },
    };
    const pageProps = {
      sourcePathHistory: [],
      handleBrowseFile: vi.fn(),
      handleBrowseFolder: vi.fn(),
      trackerUploadItems: [],
      showExternalIDInputUI: false,
      setLightboxImage: vi.fn(),
      setLightboxAlt: vi.fn(),
      trackerIconSrcByName: {},
    };
    const { rerender } = render(<InputPage facet={facet} {...pageProps} />);
    fireEvent.click(screen.getByRole("button", { name: "Original" }));
    expect(screen.getByRole("button", { name: "Original" })).toHaveClass("toggle-active");
    rerender(
      <InputPage
        facet={{ ...facet, view: { ...facet.view, preview: structuredClone(facet.view.preview) } }}
        {...pageProps}
      />,
    );
    expect(screen.getByRole("button", { name: "Original" })).toHaveClass("toggle-active");
    const refreshed = structuredClone(facet.view.preview!);
    for (const change of ["generation", "provider", "source"]) {
      if (change === "generation") refreshed.Release.Generation += 1;
      if (change === "provider") {
        refreshed.Identity.TVDBID = 78;
        refreshed.Display.Providers[0].ID = 78;
      }
      if (change === "source") refreshed.Release.SourcePath = "C:\\media\\Other.Release.2026.mkv";
      rerender(
        <InputPage
          facet={{ ...facet, view: { ...facet.view, preview: structuredClone(refreshed) } }}
          {...pageProps}
        />,
      );
      expect(screen.getByRole("button", { name: "English" })).toHaveClass("toggle-active");
      fireEvent.click(screen.getByRole("button", { name: "Original" }));
    }
    const tvdbProvider = refreshed.Display.Providers[0];
    if (tvdbProvider.Provider !== "tvdb") throw new Error("TVDB fixture missing");
    tvdbProvider.Details.TVDB.HasEnglish = false;
    rerender(
      <InputPage
        facet={{ ...facet, view: { ...facet.view, preview: structuredClone(refreshed) } }}
        {...pageProps}
      />,
    );
    expect(screen.queryByRole("group", { name: "TVDB language display" })).not.toBeInTheDocument();
  });

  it("uses provider preview images while opening full-size artwork in the lightbox", () => {
    const base = readyInputFacet(1);
    const preview = base.view.preview!;
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        preview: {
          ...preview,
          Identity: {
            ...preview.Identity,
            TVDBID: 77,
            TVmazeID: 55,
            Provenance: { ...preview.Identity.Provenance, TVDB: "resolver", TVmaze: "resolver" },
          },
          Display: {
            ...preview.Display,
            Providers: [
              ...preview.Display.Providers.map((provider) =>
                provider.Provider === "tmdb"
                  ? {
                      ...provider,
                      URL: `https://metadata.example/tmdb/${provider.ID}`,
                      Summary: {
                        ...provider.Summary,
                        PosterURL: "https://image.tmdb.org/t/p/original/poster.jpg",
                        BackdropURL: "https://image.tmdb.org/t/p/original/backdrop.jpg",
                      },
                      Details: {
                        TMDB: {
                          ...provider.Details.TMDB,
                          Logo: "https://image.tmdb.org/t/p/original/logo.png",
                        },
                      },
                    }
                  : {
                      ...provider,
                      URL: `https://metadata.example/imdb/${provider.ID}`,
                      Summary: {
                        ...provider.Summary,
                        PosterURL: "https://m.media-amazon.com/images/M/MV5BSYNTHETIC@._V1_.jpg",
                      },
                    },
              ),
              {
                Provider: "tvdb",
                ID: 77,
                DisplayID: "77",
                URL: "https://metadata.example/tvdb/77",
                Provenance: "resolver",
                SummaryAvailable: true,
                Summary: {
                  ...providerSummary("TVDB example"),
                  PosterURL: "https://images.example/tvdb/poster-original.jpg",
                },
                Details: {
                  TVDB: {
                    PosterThumbnail: "https://images.example/tvdb/poster-small.jpg",
                  } as TVDBMetadata,
                },
              },
              {
                Provider: "tvmaze",
                ID: 55,
                DisplayID: "55",
                URL: "https://metadata.example/tvmaze/55",
                Provenance: "resolver",
                SummaryAvailable: true,
                Summary: {
                  ...providerSummary("TVmaze example"),
                  PosterURL: "https://images.example/tvmaze/poster-original.jpg",
                  BackdropURL: "https://images.example/tvmaze/backdrop-original.jpg",
                },
                Details: {
                  TVmaze: {
                    PosterMedium: "https://images.example/tvmaze/poster-medium.jpg",
                    BackdropMedium: "https://images.example/tvmaze/backdrop-medium.jpg",
                  } as TVmazeMetadata,
                },
              },
            ],
          },
        },
      },
    };
    const setLightboxImage = vi.fn();
    const setLightboxAlt = vi.fn();
    render(
      <InputPage
        facet={facet}
        sourcePathHistory={[]}
        handleBrowseFile={vi.fn()}
        handleBrowseFolder={vi.fn()}
        trackerUploadItems={[]}
        showExternalIDInputUI={false}
        setLightboxImage={setLightboxImage}
        setLightboxAlt={setLightboxAlt}
        trackerIconSrcByName={{}}
      />,
    );

    expect(screen.getByRole("link", { name: "Open TMDB" })).toHaveAttribute(
      "href",
      "https://metadata.example/tmdb/101",
    );
    expect(screen.getByRole("link", { name: "Open TMDB" })).toHaveAttribute("target", "_blank");
    expect(screen.getByRole("img", { name: "TMDB poster" })).toHaveAttribute(
      "src",
      "https://image.tmdb.org/t/p/w220_and_h330_face/poster.jpg",
    );
    fireEvent.click(screen.getByRole("button", { name: "Expand TMDB poster" }));
    expect(setLightboxImage).toHaveBeenLastCalledWith(
      "https://image.tmdb.org/t/p/original/poster.jpg",
    );
    expect(setLightboxAlt).toHaveBeenLastCalledWith("TMDB poster");
    expect(screen.getByRole("img", { name: "TMDB backdrop" })).toHaveAttribute(
      "src",
      "https://image.tmdb.org/t/p/w500/backdrop.jpg",
    );
    fireEvent.click(screen.getByRole("button", { name: "Expand TMDB backdrop" }));
    expect(setLightboxImage).toHaveBeenLastCalledWith(
      "https://image.tmdb.org/t/p/original/backdrop.jpg",
    );
    expect(screen.getByRole("img", { name: "TMDB title logo" })).toHaveAttribute(
      "src",
      "https://image.tmdb.org/t/p/w300/logo.png",
    );
    fireEvent.click(screen.getByRole("button", { name: "Expand TMDB title logo" }));
    expect(setLightboxImage).toHaveBeenLastCalledWith(
      "https://image.tmdb.org/t/p/original/logo.png",
    );

    fireEvent.click(screen.getByRole("button", { name: /^IMDB/ }));
    expect(screen.getByRole("link", { name: "Open IMDB" })).toHaveAttribute(
      "href",
      "https://metadata.example/imdb/1234567",
    );
    expect(screen.getByRole("img", { name: "IMDB poster" })).toHaveAttribute(
      "src",
      "https://m.media-amazon.com/images/M/MV5BSYNTHETIC@._V1_QL75_UX190_.jpg",
    );
    expect(screen.getByRole("img", { name: "IMDB poster" }).getAttribute("srcset")).toContain(
      "_V1_QL75_UX285_.jpg 285w",
    );
    fireEvent.click(screen.getByRole("button", { name: "Expand IMDB poster" }));
    expect(setLightboxImage).toHaveBeenLastCalledWith(
      "https://m.media-amazon.com/images/M/MV5BSYNTHETIC@._V1_.jpg",
    );

    fireEvent.click(screen.getByRole("button", { name: /^TVDB/ }));
    expect(screen.getByRole("img", { name: "TVDB poster" })).toHaveAttribute(
      "src",
      "https://images.example/tvdb/poster-small.jpg",
    );
    fireEvent.click(screen.getByRole("button", { name: "Expand TVDB poster" }));
    expect(setLightboxImage).toHaveBeenLastCalledWith(
      "https://images.example/tvdb/poster-original.jpg",
    );

    fireEvent.click(screen.getByRole("button", { name: /^TVMAZE/ }));
    expect(screen.getByRole("img", { name: "TVMAZE poster" })).toHaveAttribute(
      "src",
      "https://images.example/tvmaze/poster-medium.jpg",
    );
    expect(screen.getByRole("img", { name: "TVMAZE backdrop" })).toHaveAttribute(
      "src",
      "https://images.example/tvmaze/backdrop-medium.jpg",
    );
    fireEvent.click(screen.getByRole("button", { name: "Expand TVMAZE backdrop" }));
    expect(setLightboxImage).toHaveBeenLastCalledWith(
      "https://images.example/tvmaze/backdrop-original.jpg",
    );
  });

  it("forces generated release-name omissions", () => {
    const facet = readyInputFacet(1);
    render(
      <InputPage
        facet={facet}
        sourcePathHistory={[]}
        handleBrowseFile={vi.fn()}
        handleBrowseFolder={vi.fn()}
        trackerUploadItems={[]}
        showExternalIDInputUI={false}
        setLightboxImage={vi.fn()}
        setLightboxAlt={vi.fn()}
        trackerIconSrcByName={{}}
      />,
    );

    fireEvent.click(screen.getByText("Edit Release Details"));
    fireEvent.change(screen.getByLabelText("Clear episode title"), { target: { value: "yes" } });
    fireEvent.change(screen.getByLabelText("Clear distributor"), { target: { value: "yes" } });

    expect(facet.changeReleaseName).toHaveBeenNthCalledWith(1, { NoEpisodeTitle: true });
    expect(facet.changeReleaseName).toHaveBeenNthCalledWith(2, { NoDistributor: true });
    fireEvent.change(screen.getByLabelText("Suppress edition labels"), {
      target: { value: "yes" },
    });
    expect(facet.changeReleaseName).toHaveBeenNthCalledWith(3, { NoEdition: true });
    fireEvent.change(screen.getByLabelText("Suppress edition labels"), { target: { value: "no" } });
    expect(facet.changeReleaseName).toHaveBeenNthCalledWith(4, { NoEdition: false });
  });

  it("keeps providers independently without changing a manual ID", () => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        release: {
          ...release,
          Identity: { ...release.Identity, TVDBID: 303, TVmazeID: 404 },
        },
        intent: { ...base.view.intent, identity: { TMDBID: 901, KeepTMDB: true } },
      },
    };
    const { rerender } = render(<InputCorrectionEditor facet={facet} />);
    const tmdbKeep = screen.getByRole("checkbox", { name: "Keep existing TMDB data" });
    expect(tmdbKeep).toBeChecked();
    fireEvent.click(tmdbKeep);
    expect(facet.changeIdentity).toHaveBeenLastCalledWith({ TMDBID: 901, KeepTMDB: false });
    for (const [provider, key] of [
      ["IMDb", "KeepIMDB"],
      ["TVDB", "KeepTVDB"],
      ["TVmaze", "KeepTVmaze"],
      ["MyAnimeList", "KeepMAL"],
    ] as const) {
      fireEvent.click(screen.getByRole("checkbox", { name: `Keep existing ${provider} data` }));
      expect(facet.changeIdentity).toHaveBeenLastCalledWith({
        TMDBID: 901,
        KeepTMDB: true,
        [key]: true,
      });
    }
    rerender(
      <InputCorrectionEditor
        facet={{
          ...facet,
          view: {
            ...facet.view,
            intent: { ...facet.view.intent, identity: { TMDBID: 901, KeepTMDB: false } },
          },
        }}
      />,
    );
    expect(tmdbKeep).not.toBeChecked();
    expect(screen.getByRole("textbox", { name: "TMDB ID" })).toHaveValue("901");
  });

  it("removes each metadata provider without overriding untouched IDs", () => {
    const facet = readyInputFacet(1);
    render(
      <InputPage
        facet={facet}
        sourcePathHistory={[]}
        handleBrowseFile={vi.fn()}
        handleBrowseFolder={vi.fn()}
        trackerUploadItems={[]}
        showExternalIDInputUI={false}
        setLightboxImage={vi.fn()}
        setLightboxAlt={vi.fn()}
        trackerIconSrcByName={{}}
      />,
    );

    fireEvent.click(screen.getByText("Edit Release Details"));
    fireEvent.click(screen.getByRole("button", { name: "Remove MyAnimeList ID" }));
    expect(facet.changeIdentity).toHaveBeenLastCalledWith({ MALID: 0 });

    for (const provider of ["TMDB", "IMDb", "TVDB", "TVmaze"]) {
      fireEvent.click(screen.getByRole("button", { name: `Remove ${provider} ID` }));
    }
    expect(facet.changeIdentity).toHaveBeenCalledTimes(5);
    expect(facet.changeIdentity).toHaveBeenNthCalledWith(2, { TMDBID: 0 });
    expect(facet.changeIdentity).toHaveBeenNthCalledWith(3, { IMDBID: 0 });
    expect(facet.changeIdentity).toHaveBeenNthCalledWith(4, { TVDBID: 0 });
    expect(facet.changeIdentity).toHaveBeenNthCalledWith(5, { TVmazeID: 0 });
  });

  it("retains restored removals when a provider is re-enabled", () => {
    const base = readyInputFacet(2);
    const removedIDs = {
      TMDBID: 0,
      IMDBID: 0,
      TVDBID: 0,
      TVmazeID: 0,
      MALID: 0,
    };
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        intent: { ...base.view.intent, identity: removedIDs },
        preview: {
          ...metadataPreview(2),
          Identity: { ...emptyExternalIdentity("C:\\media\\Example.mkv"), Generation: 2 },
          Display: { ReleaseName: "Example.Release.2026.1080p-GRP", Providers: [] },
        },
      },
    };
    const pageProps = {
      sourcePathHistory: [],
      handleBrowseFile: vi.fn(),
      handleBrowseFolder: vi.fn(),
      trackerUploadItems: [],
      showExternalIDInputUI: false,
      setLightboxImage: vi.fn(),
      setLightboxAlt: vi.fn(),
      trackerIconSrcByName: {},
    };
    const { rerender } = render(<InputPage facet={facet} {...pageProps} />);

    fireEvent.click(screen.getByText("Edit Release Details"));
    for (const provider of ["TMDB", "IMDb", "TVDB", "TVmaze", "MyAnimeList"]) {
      expect(screen.getByRole("button", { name: `Remove ${provider} ID` })).toBeDisabled();
    }

    fireEvent.change(screen.getByLabelText("TMDB ID"), { target: { value: "550" } });
    const reenabledIDs = { ...removedIDs, TMDBID: 550 };
    expect(facet.changeIdentity).toHaveBeenLastCalledWith(reenabledIDs);

    const reenabledFacet: InputFacet = {
      ...facet,
      view: {
        ...facet.view,
        intent: { ...facet.view.intent, identity: reenabledIDs },
      },
    };
    rerender(<InputPage facet={reenabledFacet} {...pageProps} />);
    expect(screen.getByRole("button", { name: "Remove TMDB ID" })).toBeEnabled();
    fireEvent.click(screen.getByRole("button", { name: "Refresh metadata" }));
    expect(facet.prepareSource).toHaveBeenCalledWith(
      "C:\\media\\Example.mkv",
      reenabledFacet.view.intent,
    );
  });

  for (const preparation of [
    { name: "a failed first preparation", status: "error", error: "Metadata preparation failed." },
    { name: "a first preparation without a metadata match", status: "ready", error: "" },
  ] as const) {
    it(`removes a blank provider before retrying ${preparation.name}`, () => {
      const base = inputFacet();
      const failedFacet: InputFacet = {
        ...base,
        view: {
          ...base.view,
          status: preparation.status,
          error: preparation.error,
        },
      };
      const pageProps = {
        sourcePathHistory: [],
        handleBrowseFile: vi.fn(),
        handleBrowseFolder: vi.fn(),
        trackerUploadItems: [],
        showExternalIDInputUI: false,
        setLightboxImage: vi.fn(),
        setLightboxAlt: vi.fn(),
        trackerIconSrcByName: {},
      };
      const { rerender } = render(<InputPage facet={failedFacet} {...pageProps} />);

      fireEvent.click(screen.getByText("Edit Release Details"));
      fireEvent.click(screen.getByRole("button", { name: "Remove TVDB ID" }));
      expect(failedFacet.changeIdentity).toHaveBeenLastCalledWith({ TVDBID: 0 });

      const retryFacet: InputFacet = {
        ...failedFacet,
        view: {
          ...failedFacet.view,
          intent: { ...failedFacet.view.intent, identity: { TVDBID: 0 } },
        },
      };
      rerender(<InputPage facet={retryFacet} {...pageProps} />);
      fireEvent.click(screen.getByRole("button", { name: "Retry metadata" }));
      expect(failedFacet.prepareSource).toHaveBeenCalledWith(
        "C:\\media\\Example.mkv",
        retryFacet.view.intent,
      );
    });
  }

  it("edits distributor and original-language metadata", () => {
    const facet = readyInputFacet(1);
    render(
      <InputPage
        facet={facet}
        sourcePathHistory={[]}
        handleBrowseFile={vi.fn()}
        handleBrowseFolder={vi.fn()}
        trackerUploadItems={[]}
        showExternalIDInputUI={false}
        setLightboxImage={vi.fn()}
        setLightboxAlt={vi.fn()}
        trackerIconSrcByName={{}}
      />,
    );

    fireEvent.click(screen.getByText("Edit Release Details"));
    fireEvent.change(screen.getByLabelText("Distributor"), {
      target: { value: "Example Distributor" },
    });
    expect(facet.changeMetadata).toHaveBeenLastCalledWith({
      Distributor: "Example Distributor",
    });

    fireEvent.change(screen.getByLabelText("Original language"), {
      target: { value: "ja" },
    });
    expect(facet.changeMetadata).toHaveBeenLastCalledWith({ OriginalLanguage: "ja" });
  });

  it("resets an invalid provider draft on every Auto click without resetting another field", () => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    const facet = {
      ...base,
      view: {
        ...base.view,
        release: { ...release, Identity: { ...release.Identity, TMDBID: 101 } },
      },
    };
    render(<InputCorrectionEditor facet={facet} />);
    fireEvent.change(screen.getByLabelText("IMDb ID"), { target: { value: "keep-invalid" } });
    for (const invalid of ["invalid", "invalid-again"]) {
      fireEvent.focus(screen.getByLabelText("TMDB ID"));
      fireEvent.change(screen.getByLabelText("TMDB ID"), { target: { value: invalid } });
      fireEvent.click(screen.getByRole("button", { name: "Auto TMDB ID" }));
      expect(screen.getByLabelText("TMDB ID")).toHaveValue("101");
      expect(screen.getByLabelText("TMDB ID")).toHaveAttribute("aria-invalid", "false");
      expect(screen.getByLabelText("IMDb ID")).toHaveValue("keep-invalid");
    }
    expect(facet.resetCorrection).toHaveBeenCalledTimes(2);
  });

  it("distinguishes pending edits and Auto resets from applied manual values", () => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    const applied = {
      ...base,
      view: {
        ...base.view,
        release: { ...release, Media: { ...release.Media, OriginalLanguage: "es" } },
        intent: { ...base.view.intent, metadata: { OriginalLanguage: "es" } },
      },
    };
    const { container, rerender } = render(<InputCorrectionEditor facet={applied} />);
    const row = () =>
      within(
        container.querySelector<HTMLElement>(
          '[data-correction-field="metadata.original_language"]',
        )!,
      );
    expect(row().getByText("Manual value · Applied")).toBeInTheDocument();
    const pending = {
      ...applied,
      view: {
        ...applied.view,
        correctionDirty: true,
        valueFields: [{ field: "metadata.original_language" }],
        intent: { ...base.view.intent, metadata: { OriginalLanguage: "fr" } },
      },
    };
    rerender(<InputCorrectionEditor facet={pending} />);
    expect(row().getByText("Manual change pending")).toBeInTheDocument();
    const reset = {
      ...applied,
      view: {
        ...applied.view,
        correctionDirty: true,
        intent: { ...base.view.intent, metadata: {} },
        resetFields: [{ field: "metadata.original_language" }],
      },
    };
    rerender(<InputCorrectionEditor facet={reset} />);
    expect(row().getByText("Auto reset pending")).toBeInTheDocument();
    expect(row().queryByText("Automatic value")).not.toBeInTheDocument();
    rerender(
      <InputCorrectionEditor
        facet={{
          ...base,
          view: {
            ...base.view,
            release: { ...release, Media: { ...release.Media, OriginalLanguage: "ja" } },
          },
        }}
      />,
    );
    expect(row().getByText("Automatic value")).toBeInTheDocument();
    expect(screen.getByLabelText("Original language")).toHaveValue("ja");
  });

  it("keeps explicit empty and false values visibly manual after refresh", () => {
    const base = readyInputFacet(1);
    const facet = {
      ...base,
      view: {
        ...base.view,
        release: preparedRelease(),
        intent: {
          ...base.view.intent,
          identity: { TMDBID: 0 },
          metadata: {
            OriginalLanguage: "",
            AudioLanguages: [],
            HardcodedSubs: false,
            HardcodedSubtitleLanguages: ["English (Full)"],
          },
        },
      },
    };
    const { container } = render(<InputCorrectionEditor facet={facet} />);
    for (const field of [
      "identity.tmdb",
      "metadata.original_language",
      "metadata.audio_languages",
      "metadata.hardcoded_subtitle_languages",
    ]) {
      expect(
        within(
          container.querySelector<HTMLElement>(`[data-correction-field="${field}"]`)!,
        ).getByText("Manual value · Applied"),
      ).toBeInTheDocument();
    }
    expect(screen.getByLabelText("TMDB ID")).toHaveValue("");
    expect(screen.getByRole("button", { name: "Remove TMDB ID" })).toBeDisabled();
    expect(screen.getByLabelText("Original language")).toHaveValue("");
    expect(screen.getByRole("button", { name: "Audio languages" })).toHaveTextContent("None");
    expect(screen.queryByLabelText("Hardcoded subtitles")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Hardcoded subtitle languages" })).toHaveTextContent(
      "None",
    );
  });

  it("clears only the selected language-list draft on Auto", async () => {
    const user = userEvent.setup();
    const base = readyInputFacet(1);
    render(
      <InputCorrectionEditor
        facet={{ ...base, view: { ...base.view, release: preparedRelease() } }}
      />,
    );
    await user.click(screen.getByRole("button", { name: "Audio languages" }));
    const search = screen.getByRole("searchbox", { name: "Search Audio languages" });
    await user.type(search, "Example Dialect");
    expect(search).toHaveFocus();
    await user.click(screen.getByRole("button", { name: "Auto Audio languages" }));
    expect(screen.getByRole("button", { name: "Audio languages" })).toHaveTextContent("Japanese");
    expect(
      screen.queryByRole("searchbox", { name: "Search Audio languages" }),
    ).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Audio languages" }));
    expect(screen.getByRole("searchbox", { name: "Search Audio languages" })).toHaveValue("");
    expect(screen.getByRole("checkbox", { name: "Japanese" })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: "French" })).not.toBeChecked();
    expect(screen.getByRole("button", { name: "Subtitle languages" })).toHaveTextContent("English");
  });

  it("keeps the pending metadata notice visible when release details are collapsed", () => {
    const base = readyInputFacet(1);
    const props = {
      sourcePathHistory: [],
      handleBrowseFile: vi.fn(),
      handleBrowseFolder: vi.fn(),
      trackerUploadItems: [],
      showExternalIDInputUI: false,
      setLightboxImage: vi.fn(),
      setLightboxAlt: vi.fn(),
      trackerIconSrcByName: {},
    };
    const { rerender } = render(
      <InputPage facet={{ ...base, view: { ...base.view, correctionDirty: true } }} {...props} />,
    );
    const notice = screen.getByText(/Metadata changes are pending/);
    expect(notice).toBeVisible();
    fireEvent.click(screen.getByText("Edit Release Details"));
    fireEvent.click(screen.getByText("Edit Release Details"));
    expect(notice).toBeVisible();
    rerender(<InputPage facet={base} {...props} />);
    expect(screen.queryByText(/Metadata changes are pending/)).not.toBeInTheDocument();
  });

  it("uses hardcoded language choices as the sole control and resets legacy state on Auto", async () => {
    const user = userEvent.setup();
    const base = readyInputFacet(1);
    const facet: InputFacet = { ...base, view: { ...base.view, release: preparedRelease() } };
    render(<InputCorrectionEditor facet={facet} />);
    expect(screen.queryByLabelText("Hardcoded subtitles")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Hardcoded subtitle languages" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "English (Forced)" }));
    expect(facet.changeMetadata).toHaveBeenLastCalledWith({
      HardcodedSubtitleLanguages: ["English (Forced)"],
      HardcodedSubs: true,
    });
    await user.type(
      screen.getByRole("searchbox", { name: "Search Hardcoded subtitle languages" }),
      "Custom draft",
    );
    await user.click(screen.getByRole("button", { name: "Auto Hardcoded subtitle languages" }));
    expect(
      screen.queryByRole("searchbox", { name: "Search Hardcoded subtitle languages" }),
    ).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Hardcoded subtitle languages" })).toHaveTextContent(
      "None",
    );
    expect(facet.resetCorrection).toHaveBeenCalledWith({
      field: "metadata.hardcoded_subtitle_languages",
    });
    expect(facet.resetCorrection).toHaveBeenCalledWith({ field: "metadata.hardcoded_subs" });
  });

  it("keeps explicit false, empty, and Auto correction intents distinct", async () => {
    const user = userEvent.setup();
    const base = readyInputFacet(1);
    const facet: InputFacet = {
      ...base,
      view: { ...base.view, release: preparedRelease() },
    };
    render(<InputCorrectionEditor facet={facet} />);

    fireEvent.change(screen.getByLabelText("TMDB ID"), { target: { value: "invalid" } });
    expect(screen.getByLabelText("TMDB ID")).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByRole("alert")).toHaveTextContent("Enter digits only.");
    expect(facet.changeIdentity).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "Hardcoded subtitle languages" }));
    await user.click(screen.getByRole("checkbox", { name: "Spanish" }));
    await user.click(screen.getByRole("button", { name: "Clear Hardcoded subtitle languages" }));
    await user.keyboard("{Escape}");
    expect(facet.changeMetadata).toHaveBeenCalledWith({
      HardcodedSubs: false,
      HardcodedSubtitleLanguages: [],
    });

    fireEvent.change(screen.getByLabelText("Original language"), { target: { value: "" } });
    expect(facet.changeMetadata).toHaveBeenCalledWith({ OriginalLanguage: "" });
    fireEvent.click(screen.getByRole("button", { name: "Auto Original language" }));
    expect(facet.resetCorrection).toHaveBeenCalledWith({
      field: "metadata.original_language",
    });

    fireEvent.click(screen.getByRole("button", { name: "Audio languages" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "English" }));
    expect(facet.changeMetadata).toHaveBeenCalledWith({
      AudioLanguages: ["Japanese", "English"],
    });
    fireEvent.click(screen.getByRole("button", { name: "Subtitle languages" }));
    fireEvent.click(screen.getByRole("button", { name: "Clear Subtitle languages" }));
    expect(facet.changeMetadata).toHaveBeenCalledWith({ SubtitleLanguages: [] });
  });

  it.each([
    ["movie", false],
    ["tv", true],
    ["tv", false],
  ] as const)(
    "locks provider titles and preserves the %s year policy with TVDB availability %s",
    (category, tvdbAvailable) => {
      const base = readyInputFacet(1);
      const release = preparedRelease();
      const facet: InputFacet = {
        ...base,
        view: {
          ...base.view,
          preview: {
            ...base.view.preview!,
            Display: { ...base.view.preview!.Display, TVDBNamingAvailable: tvdbAvailable },
          },
          release: { ...release, Identity: { ...release.Identity, Category: category } },
          intent: {
            ...base.view.intent,
            metadata: { Title: "Old manual title", OriginalTitle: "Old original title" },
            releaseName: { ManualYear: 2001 },
          },
        },
      };
      render(<InputCorrectionEditor facet={facet} />);
      for (const [label, value] of [
        ["Title", "Automatic Title"],
        ["Original title", "Automatic Original Title"],
      ]) {
        const field = screen.getByLabelText(label);
        expect(field).toHaveAttribute("readonly");
        expect(field).toBeDisabled();
        expect(field).toHaveValue(value);
        expect(screen.queryByRole("button", { name: `Auto ${label}` })).not.toBeInTheDocument();
        fireEvent.change(field, { target: { value: "Disallowed edit" } });
      }
      expect(facet.changeMetadata).not.toHaveBeenCalled();
      const year = screen.getByLabelText("Manual year");
      if (category === "tv" && tvdbAvailable) {
        expect(year).toHaveAttribute("readonly");
        expect(year).toBeDisabled();
        expect(year).toHaveValue(2026);
        expect(screen.queryByRole("button", { name: "Auto Manual year" })).not.toBeInTheDocument();
        fireEvent.change(year, { target: { value: "2002" } });
        expect(facet.changeReleaseName).not.toHaveBeenCalled();
        expect(screen.queryByRole("combobox", { name: "Omit year" })).not.toBeInTheDocument();
      } else {
        expect(year).not.toHaveAttribute("readonly");
        expect(year).toBeEnabled();
        expect(year).toHaveValue(2001);
        fireEvent.change(year, { target: { value: "2002" } });
        expect(facet.changeReleaseName).toHaveBeenCalledWith({ ManualYear: 2002 });
        fireEvent.change(screen.getByRole("combobox", { name: "Omit year" }), {
          target: { value: "yes" },
        });
        expect(facet.changeReleaseName).toHaveBeenLastCalledWith({
          ManualYear: 2001,
          NoYear: true,
        });
      }
      expect(screen.getByLabelText("Alternate title")).not.toHaveAttribute("readonly");
    },
  );

  it.each([
    ["movie", " TV ", true],
    ["movie", "tV", true],
    ["movie", "television", true],
    ["movie", "series", true],
    ["movie", "episode", true],
    ["tv", "movie", false],
    ["tv", " Film ", false],
    ["tv", "mOvIe", false],
    ["tv", "", true],
    ["tv", "unknown", true],
  ] as const)(
    "preserves year restrictions when category changes from %s to saved value %s",
    (preparedCategory, draftCategory, locked) => {
      const base = readyInputFacet(1);
      const release = preparedRelease();
      const facet: InputFacet = {
        ...base,
        view: {
          ...base.view,
          preview: {
            ...base.view.preview!,
            Display: { ...base.view.preview!.Display, TVDBNamingAvailable: true },
          },
          release: {
            ...release,
            Naming: { ...release.Naming, Year: 0 },
            Identity: { ...release.Identity, Category: preparedCategory },
          },
        },
      };
      const { rerender } = render(<InputCorrectionEditor facet={facet} />);
      rerender(
        <InputCorrectionEditor
          facet={{
            ...facet,
            view: {
              ...facet.view,
              intent: { ...facet.view.intent, releaseName: { Category: draftCategory } },
            },
          }}
        />,
      );
      if (locked) expect(screen.getByLabelText("Manual year")).toHaveAttribute("readonly");
      else expect(screen.getByLabelText("Manual year")).not.toHaveAttribute("readonly");
    },
  );

  it("keeps Repack explicit, cleared, automatic, and saved values separate from Edition", () => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        release: { ...release, Media: { ...release.Media, Repack: "REPACK2" } },
        intent: { ...base.view.intent, releaseName: { Edition: "Extended" } },
      },
    };
    const { container, rerender } = render(<InputCorrectionEditor facet={facet} />);
    const row = () =>
      within(
        container.querySelector<HTMLElement>('[data-correction-field="release_name.repack"]')!,
      );
    expect(screen.getByRole("combobox", { name: "Release version" })).toHaveValue("REPACK2");
    expect(row().getByText("Automatic value")).toBeInTheDocument();
    expect(
      row()
        .getAllByRole("option")
        .map((option) => option.getAttribute("value")),
    ).toEqual(["", "REPACK", "REPACK2", "REPACK3", "PROPER", "PROPER2", "PROPER3", "RERIP"]);
    for (const value of ["PROPER3", ""]) {
      fireEvent.change(screen.getByLabelText("Release version"), { target: { value } });
      expect(facet.changeReleaseName).toHaveBeenLastCalledWith({
        Edition: "Extended",
        Repack: value,
      });
      rerender(
        <InputCorrectionEditor
          facet={{
            ...facet,
            view: {
              ...facet.view,
              intent: { ...facet.view.intent, releaseName: { Edition: "Extended", Repack: value } },
            },
          }}
        />,
      );
      expect(screen.getByLabelText("Release version")).toHaveValue(value);
      expect(screen.getByLabelText("Edition")).toHaveValue("Extended");
      expect(row().getByText("Manual value · Applied")).toBeInTheDocument();
    }
    fireEvent.click(screen.getByRole("button", { name: "Auto Release version" }));
    expect(facet.resetCorrection).toHaveBeenCalledWith({ field: "release_name.repack" });
    rerender(
      <InputCorrectionEditor
        facet={{
          ...facet,
          view: {
            ...facet.view,
            resetFields: [{ field: "release_name.repack" }],
          },
        }}
      />,
    );
    expect(screen.getByLabelText("Release version")).toHaveValue("REPACK2");
    expect(row().getByText("Auto reset pending")).toBeInTheDocument();
    rerender(
      <InputCorrectionEditor
        facet={{
          ...facet,
          view: {
            ...facet.view,
            intent: {
              ...facet.view.intent,
              releaseName: { Edition: "Extended", Repack: " proper " },
            },
            corrections: {
              revision: 1,
              corrections: {
                version: 1,
                identity: {},
                releaseName: { Repack: " proper " },
                metadata: {},
              },
            },
          },
        }}
      />,
    );
    expect(screen.getByLabelText("Release version")).toHaveValue("PROPER");
    expect(row().getByText("Manual value · Applied")).toBeInTheDocument();
  });

  it("keeps an unsupported saved release version visible until correction or Auto", () => {
    const base = readyInputFacet(1);
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        release: preparedRelease(),
        intent: {
          ...base.view.intent,
          releaseName: { Edition: "Extended", Repack: "Legacy-Version" },
        },
      },
    };
    render(<InputCorrectionEditor facet={facet} />);
    const control = screen.getByRole("combobox", { name: "Release version" });
    expect(control).toHaveValue("LEGACY-VERSION");
    expect(
      within(control).getByRole("option", { name: "Unsupported current value: LEGACY-VERSION" }),
    ).toBeDisabled();
    expect(facet.view.intent.releaseName.Repack).toBe("Legacy-Version");
    expect(facet.changeReleaseName).not.toHaveBeenCalled();
    for (const value of ["PROPER", ""]) {
      fireEvent.change(control, { target: { value } });
      expect(facet.changeReleaseName).toHaveBeenLastCalledWith({
        Edition: "Extended",
        Repack: value,
      });
    }
    fireEvent.click(screen.getByRole("button", { name: "Auto Release version" }));
    expect(facet.resetCorrection).toHaveBeenCalledWith({ field: "release_name.repack" });
  });

  it("edits presentation and multiple features independently from Edition and restores Auto", () => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    let facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        release: {
          ...release,
          Media: {
            ...release.Media,
            EditionSet: "",
            Cut: "Extended",
            Edition: "",
            Presentation: "IMAX",
            ReleaseFeatures: ["hybrid", "4k_restoration"],
          },
        },
      },
    };
    const { container, rerender } = render(<InputCorrectionEditor facet={facet} />);
    const trigger = () => screen.getByRole("button", { name: "Release features" });
    expect(trigger()).toHaveTextContent("Hybrid, 4K Restoration");
    fireEvent.click(trigger());
    const renderOverrides = (releaseName: InputFacet["view"]["intent"]["releaseName"]) => {
      facet = { ...facet, view: { ...facet.view, intent: { ...facet.view.intent, releaseName } } };
      rerender(<InputCorrectionEditor facet={facet} />);
    };
    const row = (field: string) =>
      within(container.querySelector<HTMLElement>(`[data-correction-field="${field}"]`)!);
    expect(screen.getByLabelText("Edition")).toHaveValue("Extended");
    expect(screen.getByLabelText("Presentation")).toHaveValue("IMAX");
    expect(screen.getByRole("checkbox", { name: "Hybrid" })).toBeChecked();
    expect(row("release_name.presentation").getByText("Automatic value")).toBeInTheDocument();
    expect(row("release_name.release_features").getByText("Automatic value")).toBeInTheDocument();

    renderOverrides({ Edition: "Director's Cut", Presentation: null, ReleaseFeatures: null });
    expect(screen.getByLabelText("Presentation")).toHaveValue("IMAX");
    expect(screen.getByRole("checkbox", { name: "Hybrid" })).toBeChecked();
    expect(row("release_name.release_features").getByText("Automatic value")).toBeInTheDocument();

    for (const Presentation of ["Open Matte", "IMAX Open Matte", ""]) {
      fireEvent.change(screen.getByLabelText("Presentation"), { target: { value: Presentation } });
      const expected = { ...facet.view.intent.releaseName, Presentation };
      expect(facet.changeReleaseName).toHaveBeenLastCalledWith(expected);
      renderOverrides(expected);
      expect(screen.getByLabelText("Presentation")).toHaveValue(Presentation);
      expect(screen.getByLabelText("Edition")).toHaveValue("Director's Cut");
    }
    fireEvent.click(screen.getByRole("checkbox", { name: "Extras" }));
    expect(facet.changeReleaseName).toHaveBeenLastCalledWith({
      ...facet.view.intent.releaseName,
      ReleaseFeatures: ["hybrid", "4k_restoration", "extras"],
    });
    renderOverrides({
      ...facet.view.intent.releaseName,
      ReleaseFeatures: ["hybrid", "4k_restoration", "extras"],
    });
    expect(trigger()).toHaveTextContent("Hybrid, 4K Restoration, Extras");
    fireEvent.click(trigger());
    expect(screen.queryByRole("checkbox", { name: "Extras" })).not.toBeInTheDocument();
    fireEvent.click(trigger());
    expect(screen.getByRole("checkbox", { name: "Extras" })).toBeChecked();
    fireEvent.click(screen.getByRole("checkbox", { name: "Hybrid" }));
    expect(facet.changeReleaseName).toHaveBeenLastCalledWith({
      ...facet.view.intent.releaseName,
      ReleaseFeatures: ["4k_restoration", "extras"],
    });
    fireEvent.click(screen.getByRole("button", { name: "None Release features" }));
    expect(facet.changeReleaseName).toHaveBeenLastCalledWith({
      ...facet.view.intent.releaseName,
      ReleaseFeatures: [],
    });
    renderOverrides({ ...facet.view.intent.releaseName, ReleaseFeatures: [] });
    expect(trigger()).toHaveTextContent("None");
    for (const checkbox of row("release_name.release_features").getAllByRole("checkbox")) {
      expect(checkbox).not.toBeChecked();
    }
    expect(
      row("release_name.release_features").getByText("Manual value · Applied"),
    ).toBeInTheDocument();
    for (const [label, field] of [
      ["Presentation", "presentation"],
      ["Release features", "release_features"],
    ]) {
      fireEvent.click(screen.getByRole("button", { name: `Auto ${label}` }));
      expect(facet.resetCorrection).toHaveBeenLastCalledWith({ field: `release_name.${field}` });
    }
    renderOverrides({ Edition: "Director's Cut" });
    expect(trigger()).toHaveAttribute("aria-expanded", "false");
    expect(trigger()).toHaveTextContent("Hybrid, 4K Restoration");
    fireEvent.click(trigger());
    expect(screen.getByLabelText("Presentation")).toHaveValue("IMAX");
    expect(screen.getByRole("checkbox", { name: "Hybrid" })).toBeChecked();
  });

  it.each([{ ReleaseFeatures: null }, { ReleaseFeatures: [] }] as const)(
    "hydrates saved feature selection $ReleaseFeatures without falling back for None",
    ({ ReleaseFeatures }) => {
      const base = readyInputFacet(1);
      const release = preparedRelease();
      const facet: InputFacet = {
        ...base,
        view: {
          ...base.view,
          release: { ...release, Media: { ...release.Media, ReleaseFeatures: ["hybrid"] } },
          intent: { ...base.view.intent, releaseName: { ReleaseFeatures } },
          corrections: {
            revision: 1,
            corrections: {
              version: 1,
              identity: {},
              releaseName: { ReleaseFeatures },
              metadata: {},
            },
          },
        },
      };
      const { container } = render(<InputCorrectionEditor facet={facet} />);
      const row = within(
        container.querySelector<HTMLElement>(
          '[data-correction-field="release_name.release_features"]',
        )!,
      );
      expect(row.getByRole("button", { name: "Release features" })).toHaveTextContent(
        ReleaseFeatures === null ? "Hybrid" : "None",
      );
      fireEvent.click(row.getByRole("button", { name: "Release features" }));
      const hybrid = row.getByRole("checkbox", { name: "Hybrid" });
      if (ReleaseFeatures === null) {
        expect(hybrid).toBeChecked();
        expect(row.getByText("Automatic value")).toBeInTheDocument();
      } else {
        expect(hybrid).not.toBeChecked();
        expect(row.getByText("Manual value · Applied")).toBeInTheDocument();
      }
      expect(facet.changeReleaseName).not.toHaveBeenCalled();
    },
  );

  it("opens the feature dropdown with the keyboard and restores trigger focus on Escape", async () => {
    const user = userEvent.setup();
    const base = readyInputFacet(1);
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        release: preparedRelease(),
        intent: { ...base.view.intent, releaseName: { ReleaseFeatures: ["hybrid"] } },
      },
    };
    render(<InputCorrectionEditor facet={facet} />);
    const trigger = screen.getByRole("button", { name: "Release features" });
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(trigger).toHaveTextContent("Hybrid");
    expect(screen.queryByRole("checkbox", { name: "Hybrid" })).not.toBeInTheDocument();
    trigger.focus();
    await user.keyboard("{Enter}");
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    const group = screen.getByRole("group", { name: "Release features" });
    expect(group.id).toBe(trigger.getAttribute("aria-controls"));
    await user.tab();
    expect(screen.getByRole("button", { name: "None Release features" })).toHaveFocus();
    await user.tab();
    expect(screen.getByRole("checkbox", { name: "Hybrid" })).toHaveFocus();
    await user.keyboard(" ");
    expect(facet.changeReleaseName).toHaveBeenLastCalledWith({ ReleaseFeatures: [] });
    await user.keyboard("{Escape}");
    expect(trigger).toHaveFocus();
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    await user.keyboard(" ");
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    await user.tab({ shift: true });
    expect(trigger).not.toHaveFocus();
    expect(trigger).toHaveAttribute("aria-expanded", "false");
  });

  it("keeps features selected when their group caption is clicked", () => {
    const base = readyInputFacet(1);
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        release: preparedRelease(),
        intent: {
          ...base.view.intent,
          releaseName: { ReleaseFeatures: ["hybrid", "4k_restoration"] },
        },
      },
    };
    render(<InputCorrectionEditor facet={facet} />);
    fireEvent.click(screen.getByText("Release features", { exact: true }));
    expect(facet.changeReleaseName).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Release features" }));
    const group = screen.getByRole("group", { name: "Release features" });
    expect(within(group).getByRole("checkbox", { name: "Hybrid" })).toBeChecked();
    expect(within(group).getByRole("checkbox", { name: "4K Restoration" })).toBeChecked();
    fireEvent.click(within(group).getByRole("button", { name: "None Release features" }));
    expect(facet.changeReleaseName).toHaveBeenCalledExactlyOnceWith({ ReleaseFeatures: [] });
  });

  it("preserves unsupported presentation and features until explicitly corrected", () => {
    const base = readyInputFacet(1);
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        release: preparedRelease(),
        intent: {
          ...base.view.intent,
          releaseName: {
            Edition: "Extended",
            Presentation: "Legacy presentation",
            ReleaseFeatures: ["legacy_feature", "hybrid"],
          },
        },
      },
    };
    render(<InputCorrectionEditor facet={facet} />);
    const trigger = screen.getByRole("button", { name: "Release features" });
    expect(trigger).toHaveTextContent("Unsupported current value: legacy_feature, Hybrid");
    fireEvent.click(trigger);
    expect(screen.getByLabelText("Presentation")).toHaveValue("Legacy presentation");
    expect(
      screen.getByRole("option", { name: "Unsupported current value: Legacy presentation" }),
    ).toBeDisabled();
    expect(
      screen.getByRole("checkbox", { name: "Unsupported current value: legacy_feature" }),
    ).toBeChecked();
    expect(facet.changeReleaseName).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("checkbox", { name: "Extras" }));
    expect(facet.changeReleaseName).toHaveBeenLastCalledWith({
      ...facet.view.intent.releaseName,
      ReleaseFeatures: ["legacy_feature", "hybrid", "extras"],
    });
    fireEvent.change(screen.getByLabelText("Edition"), { target: { value: "Custom Cut" } });
    expect(facet.changeReleaseName).toHaveBeenLastCalledWith({
      ...facet.view.intent.releaseName,
      Edition: "Custom Cut",
    });
    fireEvent.click(
      screen.getByRole("checkbox", { name: "Unsupported current value: legacy_feature" }),
    );
    expect(facet.changeReleaseName).toHaveBeenLastCalledWith({
      ...facet.view.intent.releaseName,
      ReleaseFeatures: ["hybrid"],
    });
  });

  it("sets, clears and restores Auto for 3D independently", () => {
    const base = readyInputFacet(1);
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        release: preparedRelease(),
        intent: { ...base.view.intent, releaseName: { Edition: "Extended" } },
      },
    };
    render(<InputCorrectionEditor facet={facet} />);
    const control = screen.getByRole("combobox", { name: "3D" });
    expect(control).toHaveValue("auto");
    fireEvent.change(control, { target: { value: "yes" } });
    expect(facet.changeReleaseName).toHaveBeenLastCalledWith({ Edition: "Extended", ThreeD: true });
    fireEvent.change(control, { target: { value: "no" } });
    expect(facet.changeReleaseName).toHaveBeenLastCalledWith({
      Edition: "Extended",
      ThreeD: false,
    });
    fireEvent.change(control, { target: { value: "auto" } });
    expect(facet.resetCorrection).toHaveBeenCalledWith({ field: "release_name.three_d" });
  });

  it("renders the complete source-level correction inventory", () => {
    const base = readyInputFacet(1);
    const facet: InputFacet = {
      ...base,
      view: { ...base.view, release: preparedRelease() },
    };
    const { container } = render(<InputCorrectionEditor facet={facet} />);
    const rendered = [...container.querySelectorAll<HTMLElement>("[data-correction-field]")]
      .filter((element) => !element.dataset.trackId)
      .map((element) => element.dataset.correctionField);

    expect(rendered).toEqual([
      "identity.tmdb",
      "identity.imdb",
      "identity.tvdb",
      "identity.tvmaze",
      "identity.mal",
      "release_name.category",
      "release_name.type",
      "release_name.source",
      "release_name.resolution",
      "release_name.tag",
      "release_name.service",
      "release_name.edition",
      "release_name.presentation",
      "release_name.release_features",
      "release_name.repack",
      "release_name.season",
      "release_name.episode",
      "release_name.episode_title",
      "release_name.manual_year",
      "release_name.manual_date",
      "release_name.region",
      "release_name.use_season_episode",
      "release_name.three_d",
      "release_name.no_season",
      "release_name.no_year",
      "release_name.no_aka",
      "release_name.no_tag",
      "release_name.no_episode_title",
      "release_name.no_distributor",
      "release_name.no_edition",
      "release_name.no_dub",
      "release_name.no_dual",
      "release_name.dual_audio",
      "metadata.distributor",
      "metadata.original_language",
      "metadata.title",
      "metadata.alternate_title",
      "metadata.original_title",
      "metadata.genres",
      "metadata.audio_languages",
      "metadata.subtitle_languages",
      "metadata.hardcoded_subtitle_languages",
      "metadata.personal_release",
      "metadata.commentary",
      "metadata.web_dv",
      "metadata.stream_optimized",
      "metadata.anime",
    ]);
  });

  it("renders persisted releases that predate effective media facts", () => {
    const base = readyInputFacet(1);
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        release: {
          Generation: 1,
          Naming: { ReleaseName: "Example.Release.2026.1080p.GRP" },
          Identity: emptyExternalIdentity("C:\\media\\Example.mkv"),
        } as NonNullable<InputFacet["view"]["release"]>,
      },
    };

    render(<InputCorrectionEditor facet={facet} />);

    expect(screen.getByLabelText("Service")).toHaveValue("");
    expect(screen.getByText("No inspected audio or subtitle tracks.")).toBeInTheDocument();
  });

  it("shows inspected disc audio provenance without deriving commentary from hidden tracks", () => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    release.Media.Tracks[0] = {
      ...release.Media.Tracks[0],
      DiscID: "disc-1",
      PlaylistID: "00800.MPLS",
      NativeID: "",
      BitrateBitsPerSecond: 640000,
      Hidden: true,
      Commentary: false,
    };
    render(<InputCorrectionEditor facet={{ ...base, view: { ...base.view, release } }} />);
    expect(
      screen.getByText(
        /Disc: disc-1 · Playlist: 00800.MPLS · Ordinal: 1 · Bitrate: 640000 bps · Hidden: yes · Commentary: no/,
      ),
    ).toBeInTheDocument();
    expect(base.changeMetadata).not.toHaveBeenCalled();
  });

  it("does not invent BDInfo bitrate or hidden evidence for file audio tracks", () => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    render(<InputCorrectionEditor facet={{ ...base, view: { ...base.view, release } }} />);
    expect(screen.queryByText(/Hidden:/)).not.toBeInTheDocument();
    expect(screen.queryByText(/Bitrate:/)).not.toBeInTheDocument();
  });

  it("edits soundtrack origin without changing the inspected track languages", () => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    release.Media.Tracks[0].Role = "programme";
    release.Media.Tracks[0].Languages = ["Multiple Languages"];
    const language = {
      trackId: "audio:resource-1:1",
      languages: ["Japanese", "English"],
      manifestFingerprint: "a".repeat(64),
    };
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        release,
        intent: { ...base.view.intent, metadata: { TrackLanguages: [language] } },
      },
    };
    render(<InputCorrectionEditor facet={facet} />);
    const control = screen.getByLabelText("Audio track 1 soundtrack origin");
    expect(control).toHaveValue("");
    fireEvent.change(control, { target: { value: "original" } });
    expect(facet.changeMetadata).toHaveBeenCalledWith({
      TrackLanguages: [language],
      TrackAudioOrigins: [
        { trackId: "audio:resource-1:1", origin: "original", manifestFingerprint: "a".repeat(64) },
      ],
    });
    fireEvent.click(screen.getByRole("button", { name: "Auto Audio track 1 soundtrack origin" }));
    expect(facet.resetCorrection).toHaveBeenCalledWith({
      field: "metadata.track_audio_origins",
      trackId: "audio:resource-1:1",
    });
    expect(screen.queryByLabelText("Subtitle track 1 soundtrack origin")).not.toBeInTheDocument();
  });

  it("shows one origin question for the backend tracker scope and no commentary origin control", () => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    release.Media.Tracks[0].Role = "programme";
    const readiness = {
      id: "origin-review",
      workflowId: "workflow-1",
      revision: 1,
      createdAt: "2026-10-24T00:00:00Z",
      factInstructions: { id: "facts-1", revision: 1 },
      release: { SourcePath: "C:\\media\\Example.mkv", Generation: 1 },
      requirementsFingerprint: "a".repeat(64),
      status: "completed" as const,
      fields: [
        {
          key: "metadata.track_audio_origins.audio:resource-1:1",
          trackId: "audio:resource-1:1",
          correctionField: "metadata.track_audio_origins",
          status: "missing" as const,
          disposition: "strict" as const,
          trackerIds: ["ONE", "TWO"],
        },
      ],
    };
    const { rerender } = render(
      <InputCorrectionEditor facet={{ ...base, view: { ...base.view, release, readiness } }} />,
    );
    expect(screen.getByTestId("input-track-coverage")).toHaveAttribute("open");
    expect(screen.getAllByLabelText("Audio track 1 soundtrack origin")).toHaveLength(1);
    expect(screen.getByText(/Soundtrack origin review required for ONE, TWO/)).toBeInTheDocument();
    expect(
      screen.queryByText(/Language identification required for ONE, TWO/),
    ).not.toBeInTheDocument();
    release.Media.Tracks[0].Role = "commentary";
    rerender(
      <InputCorrectionEditor facet={{ ...base, view: { ...base.view, release, readiness } }} />,
    );
    expect(screen.queryByLabelText("Audio track 1 soundtrack origin")).not.toBeInTheDocument();
  });

  it("opens source language correction once for all selected trackers needing it", () => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    release.Media.Tracks[0].Languages = [];
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        release,
        readiness: {
          id: "input-language-review",
          workflowId: "workflow-1",
          revision: 1,
          createdAt: "2026-10-23T06:00:00Z",
          factInstructions: { id: "facts-1", revision: 1 },
          release: { SourcePath: "C:\\media\\Example.mkv", Generation: 1 },
          requirementsFingerprint: "a".repeat(64),
          status: "completed",
          fields: [
            {
              key: "metadata.track_languages.audio:resource-1:1",
              trackId: "audio:resource-1:1",
              correctionField: "metadata.track_languages",
              status: "missing",
              disposition: "strict",
              trackerIds: ["ONE", "TWO"],
            },
          ],
        },
      },
    };
    render(<InputCorrectionEditor facet={facet} />);
    expect(screen.getByTestId("input-track-coverage")).toHaveAttribute("open");
    expect(screen.getAllByLabelText("Audio track 1 languages")).toHaveLength(1);
    expect(screen.getByText(/Language identification required for ONE, TWO/)).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Audio track 1 languages"), {
      target: { value: "Japanese" },
    });
    expect(facet.changeMetadata).toHaveBeenCalledWith({
      TrackLanguages: [
        {
          trackId: "audio:resource-1:1",
          languages: ["Japanese"],
          manifestFingerprint: "a".repeat(64),
        },
      ],
    });
  });

  it("binds track corrections and source options to their typed facet commands", () => {
    const base = readyInputFacet(1);
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        release: preparedRelease(),
        selectedTrackers: ["AITHER"],
      },
    };
    render(<InputCorrectionEditor facet={facet} />);

    expect(screen.getByText(/Track coverage is incomplete/)).toBeInTheDocument();
    expect(screen.getByLabelText("Audio track 1 languages")).toBeInTheDocument();
    expect(screen.getByLabelText("Subtitle track 1 languages")).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Audio track 1 languages"), {
      target: { value: "Japanese, English" },
    });
    expect(facet.changeMetadata).toHaveBeenCalledWith({
      TrackLanguages: [
        {
          trackId: "audio:resource-1:1",
          languages: ["Japanese", "English"],
          manifestFingerprint: "a".repeat(64),
        },
      ],
    });
    fireEvent.click(screen.getByRole("button", { name: "Auto Audio track 1 languages" }));
    expect(facet.resetCorrection).toHaveBeenCalledWith({
      field: "metadata.track_languages",
      trackId: "audio:resource-1:1",
    });

    expect(screen.getByTestId("input-source-options")).not.toHaveAttribute("open");
    fireEvent.click(screen.getByText("Source options", { exact: true }));
    fireEvent.change(screen.getByLabelText("AITHER source ID"), { target: { value: "123" } });
    expect(facet.changeTrackerSourceID).toHaveBeenCalledWith("AITHER", "123");
    fireEvent.click(screen.getByLabelText("Collect existing tracker images"));
    expect(facet.changePreparationPolicy).toHaveBeenCalledWith({
      keepFolder: false,
      keepImages: true,
      onlyID: false,
    });
  });

  it("renders backend tracker schemas, readiness, and stale correction evidence", () => {
    const base = readyInputFacet(1);
    const priorBinding = {
      category: "movie",
      providerIds: { tmdbId: 101, imdbId: 0, tvdbId: 0, tvmazeId: 0, malId: 0 },
      sourceFingerprint: "a".repeat(64),
    };
    const currentBinding = {
      ...priorBinding,
      category: "tv",
      providerIds: { ...priorBinding.providerIds, tmdbId: 202 },
      sourceFingerprint: "b".repeat(64),
    };
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        release: preparedRelease(),
        intent: { ...base.view.intent, metadata: { AlternateTitle: "Saved alternate title" } },
        corrections: {
          revision: 4,
          corrections: {
            version: 1,
            identity: {},
            releaseName: {},
            metadata: { AlternateTitle: "Saved alternate title" },
            staleContentFields: ["metadata.alternate_title"],
            contentBindings: { "metadata.alternate_title": priorBinding },
          },
        },
        readiness: {
          id: "input-readiness-1",
          workflowId: "workflow-1",
          revision: 8,
          release: { SourcePath: "C:\\media\\Example.mkv", Generation: 1 },
          factInstructions: { id: "facts-1", revision: 4 },
          correctionRevision: 4,
          selectedTrackerIds: ["PTP"],
          requirementsFingerprint: "c".repeat(64),
          fields: [
            {
              key: "genres",
              correctionField: "metadata.genres",
              trackerIds: ["PTP"],
              status: "missing",
              disposition: "strict",
              message: "Genres are required.",
            },
          ],
          schemas: [
            {
              Tracker: "PTP",
              Fields: [
                {
                  Key: "no_english_subtitles",
                  Label: "No English subtitles",
                  Kind: "select",
                  Options: ["auto", "yes", "no"],
                  Value: "yes",
                  Placeholder: "",
                  Help: "Use Auto unless explicit intent is needed.",
                  Required: true,
                },
              ],
            },
          ],
          requiredActions: [
            {
              id: "confirm-title",
              kind: "confirm_correction",
              prompt: "Confirm the saved title for the current content.",
              status: "pending",
              workflowRevision: 8,
              createdAt: "2026-09-09T00:00:00Z",
              correctionConfirmation: {
                revision: 4,
                fields: ["metadata.alternate_title"],
                previousBindings: { "metadata.alternate_title": priorBinding },
                currentBinding,
              },
            },
          ],
          status: "blocked",
          createdAt: "2026-09-09T00:00:00Z",
        },
      },
    };
    const { rerender } = render(<InputCorrectionEditor facet={facet} />);

    expect(screen.getByTestId("input-tracker-fields")).not.toHaveAttribute("open");
    expect(screen.getByTestId("input-readiness")).not.toHaveAttribute("open");
    fireEvent.click(screen.getByText("Tracker Input", { exact: true }));
    fireEvent.click(screen.getByText("Input readiness", { exact: true }));
    expect(screen.getByText("Genres are required.", { exact: false })).toBeInTheDocument();
    expect(screen.getByText(/saved for movie.*TMDB 101.*current tv.*TMDB 202/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Confirm saved Alternate title" }));
    expect(facet.confirmCorrection).toHaveBeenCalledWith({ field: "metadata.alternate_title" });
    expect(screen.getByLabelText("PTP No English subtitles")).toHaveValue("yes");
    fireEvent.change(screen.getByLabelText("PTP No English subtitles"), {
      target: { value: "auto" },
    });
    expect(facet.changeTrackerInputAnswer).toHaveBeenCalledWith(
      "PTP",
      "no_english_subtitles",
      null,
    );
    rerender(
      <InputCorrectionEditor
        facet={{
          ...facet,
          view: {
            ...facet.view,
            trackerInputAnswers: { PTP: { no_english_subtitles: null } },
          },
        }}
      />,
    );
    expect(screen.getByLabelText("PTP No English subtitles")).toHaveValue("auto");
  });
});

it.each([
  ["", "", "IMAX", "", ""],
  ["Director's Cut", "", "", "", "Director's Cut"],
  ["Extended Cut", "Collector's", "IMAX", "", "Extended Cut Collector's"],
  ["Theatrical / Extended", "", "IMAX", "2in1", "2in1"],
])(
  "displays canonical edition parts for correction (%s)",
  (Cut, Edition, Presentation, EditionSet, expected) => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        release: {
          ...release,
          Media: { ...release.Media, Cut, Edition, Presentation, EditionSet },
        },
      },
    };
    const { rerender } = render(<InputCorrectionEditor facet={facet} />);
    expect(screen.getByLabelText("Edition")).toHaveValue(expected);

    for (const Edition of ["Custom Edition", ""]) {
      fireEvent.change(screen.getByLabelText("Edition"), { target: { value: Edition } });
      expect(facet.changeReleaseName).toHaveBeenLastCalledWith({ Edition });
      rerender(
        <InputCorrectionEditor
          facet={{
            ...facet,
            view: { ...facet.view, intent: { ...facet.view.intent, releaseName: { Edition } } },
          }}
        />,
      );
      expect(screen.getByLabelText("Edition")).toHaveValue(Edition);
    }
    fireEvent.click(screen.getByRole("button", { name: "Auto Edition" }));
    expect(facet.resetCorrection).toHaveBeenCalledWith({ field: "release_name.edition" });
    rerender(<InputCorrectionEditor facet={facet} />);
    expect(screen.getByLabelText("Edition")).toHaveValue(expected);
  },
);

describe("saved correction review", () => {
  const reviewFacet = (): InputFacet => {
    const base = inputFacet();
    const previous = {
      category: "movie",
      sourceFingerprint: "previous-source",
      providerIds: { tmdbId: 101, imdbId: 0, tvdbId: 0, tvmazeId: 0, malId: 0 },
    };
    return {
      ...base,
      view: {
        ...base.view,
        status: "awaiting_input",
        selectedSource: base.view.sourceDraft,
        intent: {
          ...base.view.intent,
          metadata: { AlternateTitle: "Saved example", Genres: ["Drama"] },
        },
        corrections: {
          revision: 4,
          corrections: {
            version: 1,
            identity: {},
            releaseName: { Edition: "Unrelated edition" },
            metadata: { AlternateTitle: "Saved example", Genres: ["Drama"] },
            staleContentFields: ["metadata.alternate_title", "metadata.genres"],
            contentBindings: { "metadata.alternate_title": previous, "metadata.genres": previous },
          },
        },
        correctionReview: {
          revision: 4,
          fields: ["metadata.alternate_title", "metadata.genres"],
          previousBindings: { "metadata.alternate_title": previous, "metadata.genres": previous },
          currentBinding: {
            ...previous,
            category: "tv",
            sourceFingerprint: "current-source",
            providerIds: { ...previous.providerIds, tmdbId: 0 },
          },
        },
      },
    };
  };

  it("shows affected values and changed evidence before any release snapshot exists", () => {
    const facet = reviewFacet();
    render(<InputPage facet={facet} {...inputPageProps()} />);
    const panel = screen.getByRole("region", { name: "Saved values need review" });
    expect(within(panel).getByText("Saved example")).toBeInTheDocument();
    expect(within(panel).getByText("Drama")).toBeInTheDocument();
    expect(within(panel).getAllByText(/source identity changed/i)).toHaveLength(2);
    expect(within(panel).getAllByText(/movie.*tv/i)).toHaveLength(2);
    expect(within(panel).getAllByText(/TMDB.*101.*unavailable/i)).toHaveLength(2);
    expect(within(panel).getAllByText(/automatic value.*not available/i)).toHaveLength(2);
    expect(within(panel).queryByText("Unrelated edition")).not.toBeInTheDocument();
    expect(screen.queryByText("Workflow release snapshot is unavailable.")).not.toBeInTheDocument();
    expect(within(panel).getByRole("button", { name: "Apply and continue" })).toBeDisabled();
  });

  it("queues keep, edit, and selected automatic resets through existing correction controls", () => {
    const facet = reviewFacet();
    render(<InputPage facet={facet} {...inputPageProps()} />);
    const alternate = screen.getByRole("group", { name: "Alternate title" });
    fireEvent.click(within(alternate).getByRole("button", { name: "Keep saved value" }));
    expect(facet.confirmCorrection).toHaveBeenCalledWith({ field: "metadata.alternate_title" });
    fireEvent.change(within(alternate).getByLabelText("Edit Alternate title"), {
      target: { value: "Replacement example" },
    });
    expect(facet.changeMetadata).toHaveBeenCalledWith({
      AlternateTitle: "Replacement example",
      Genres: ["Drama"],
    });
    fireEvent.click(within(alternate).getByRole("button", { name: "Use automatic value" }));
    expect(facet.resetCorrection).toHaveBeenCalledWith({ field: "metadata.alternate_title" });
    fireEvent.click(
      screen.getByRole("button", { name: "Use automatic values for all affected fields" }),
    );
    expect(facet.resetCorrection).toHaveBeenCalledTimes(3);
    expect(facet.resetCorrection).toHaveBeenLastCalledWith({ field: "metadata.genres" });
  });

  it("lists every supported content-bound correction, preserving explicit empty and zero values", () => {
    const base = reviewFacet();
    const fields = [
      "metadata.title",
      "metadata.alternate_title",
      "metadata.original_title",
      "metadata.genres",
      "metadata.original_language",
      "release_name.manual_year",
      "release_name.manual_date",
      "release_name.season",
      "release_name.episode",
      "release_name.episode_title",
    ];
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        correctionReview: { ...base.view.correctionReview!, fields },
        corrections: {
          ...base.view.corrections!,
          corrections: {
            ...base.view.corrections!.corrections,
            metadata: {
              Title: "Example title",
              AlternateTitle: "",
              OriginalTitle: "Example original",
              Genres: [],
              OriginalLanguage: "en",
            },
            releaseName: {
              ManualYear: 0,
              ManualDate: "2026-10-04",
              Season: "01",
              Episode: "02",
              EpisodeTitle: "Example episode",
            },
          },
        },
      },
    };
    render(<InputPage facet={facet} {...inputPageProps()} />);
    for (const label of [
      "Title",
      "Alternate title",
      "Original title",
      "Genres",
      "Original language",
      "Manual year",
      "Manual date",
      "Season",
      "Episode",
      "Episode title",
    ]) {
      expect(screen.getByRole("group", { name: label })).toBeInTheDocument();
    }
    expect(screen.getByText("Empty value")).toBeInTheDocument();
    expect(screen.getByText("Empty list")).toBeInTheDocument();
    expect(
      within(screen.getByRole("group", { name: "Manual year" })).getByText("0"),
    ).toBeInTheDocument();
  });

  it("applies pending choices and preserves provider-owned edit restrictions", () => {
    const base = reviewFacet();
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        preview: {
          ...metadataPreview(1),
          Display: { ...metadataPreview(1).Display, TVDBNamingAvailable: true },
        },
        correctionDirty: true,
        confirmFields: [{ field: "metadata.alternate_title" }],
        correctionReview: {
          ...base.view.correctionReview!,
          fields: ["metadata.alternate_title", "metadata.title", "release_name.manual_year"],
        },
        corrections: {
          ...base.view.corrections!,
          corrections: {
            ...base.view.corrections!.corrections,
            metadata: { Title: "Saved title", AlternateTitle: "Saved example" },
            releaseName: { ManualYear: 2026 },
          },
        },
      },
    };
    render(<InputPage facet={facet} {...inputPageProps()} />);
    expect(screen.getByLabelText("Edit Title")).toBeDisabled();
    expect(screen.getByLabelText("Edit Manual year")).toBeDisabled();
    expect(
      within(screen.getByRole("group", { name: "Manual year" })).getByRole("button", {
        name: "Keep saved value",
      }),
    ).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Apply and continue" }));
    expect(facet.prepareSource).toHaveBeenCalledWith(facet.view.selectedSource, facet.view.intent);
  });
});

it("offers supported Input choices and applies their canonical correction values", () => {
  const facet = inputFacet();
  render(<InputCorrectionEditor facet={facet} />);
  for (const [label, value] of [
    ["Category", "movie"],
    ["Type", "WEBDL"],
    ["Source", "Blu-ray"],
    ["Resolution", "1080p"],
  ]) {
    const choice = screen.getByRole("combobox", { name: label });
    expect([...choice.querySelectorAll("option")].some((option) => option.value === value)).toBe(
      true,
    );
    fireEvent.change(choice, { target: { value } });
    expect(facet.changeReleaseName).toHaveBeenLastCalledWith({ [label]: value });
  }
  const service = screen.getByRole("combobox", { name: "Service" });
  fireEvent.focus(service);
  const initialCount = screen.getAllByRole("option").length;
  fireEvent.change(service, { target: { value: "AMZ" } });
  fireEvent.click(screen.getByRole("option", { name: "Amazon Prime Video (AMZN)" }));
  expect(facet.changeReleaseName).toHaveBeenLastCalledWith({ Service: "AMZN" });
  fireEvent.click(screen.getByRole("button", { name: "Browse Service" }));
  expect(screen.getAllByRole("option")).toHaveLength(initialCount);
});

it("keeps blank and unknown saved dropdown values and resets local search with Auto", () => {
  const base = inputFacet();
  const facet: InputFacet = {
    ...base,
    view: {
      ...base.view,
      intent: {
        ...base.view.intent,
        releaseName: { Category: "Legacy", Type: "", Service: "Custom service" },
      },
    },
  };
  const { rerender, unmount } = render(<InputCorrectionEditor facet={facet} />);
  expect(screen.getByRole("combobox", { name: "Category" })).toHaveValue("Legacy");
  expect(screen.getByRole("combobox", { name: "Type" })).toHaveValue("");
  const service = screen.getByRole("combobox", { name: "Service" });
  expect(service).toHaveValue("Custom service");
  fireEvent.change(service, { target: { value: "AMZ" } });
  fireEvent.click(screen.getByRole("button", { name: "Auto Service" }));
  expect(facet.resetCorrection).toHaveBeenLastCalledWith({ field: "release_name.service" });
  rerender(<InputCorrectionEditor facet={base} />);
  expect(screen.getByRole("combobox", { name: "Service" })).toHaveAttribute(
    "aria-expanded",
    "false",
  );
  unmount();
  render(<InputCorrectionEditor facet={facet} />);
  expect(screen.getByRole("combobox", { name: "Service" })).toHaveValue("Custom service");
});

it("shows automatic choices and confirms retained values without changing correction semantics", () => {
  const base = inputFacet();
  const facet: InputFacet = {
    ...base,
    view: {
      ...base.view,
      release: preparedRelease(),
      intent: { ...base.view.intent, releaseName: { Service: "NF" } },
      corrections: {
        revision: 1,
        corrections: {
          version: 1,
          identity: {},
          metadata: {},
          releaseName: { Service: "NF" },
          staleContentFields: ["release_name.service"],
          contentBindings: {},
        },
      },
    },
  };
  render(<InputCorrectionEditor facet={facet} />);
  expect(screen.getByRole("combobox", { name: "Category" })).toHaveValue("movie");
  expect(screen.getByRole("combobox", { name: "Type" })).toHaveValue("ENCODE");
  expect(screen.getByRole("combobox", { name: "Source" })).toHaveValue("BluRay");
  expect(screen.getByRole("combobox", { name: "Resolution" })).toHaveValue("1080p");
  expect(screen.getByRole("combobox", { name: "Service" })).toHaveValue("NF");
  fireEvent.click(screen.getByRole("button", { name: "Confirm saved Service" }));
  expect(facet.confirmCorrection).toHaveBeenCalledWith({ field: "release_name.service" });
  expect(facet.changeReleaseName).not.toHaveBeenCalled();
  const region = screen.getByRole("combobox", { name: "Release country" });
  expect(region).toHaveValue("A");
  fireEvent.focus(region);
  const count = within(
    screen.getByRole("listbox", { name: "Release country suggestions" }),
  ).getAllByRole("option").length;
  expect(count).toBeGreaterThan(20);
  fireEvent.change(region, { target: { value: "kIngdom" } });
  expect(screen.getByRole("option", { name: "United Kingdom (GBR)" })).toBeInTheDocument();
  fireEvent.keyDown(region, { key: "ArrowDown" });
  fireEvent.keyDown(region, { key: "Enter" });
  expect(facet.changeReleaseName).toHaveBeenLastCalledWith({ Service: "NF", Region: "GBR" });
});

it("browses the shared distributor catalog and applies names while preserving custom and numeric corrections", () => {
  const base = inputFacet();
  const facet: InputFacet = { ...base, view: { ...base.view, release: preparedRelease() } };
  const { rerender } = render(<InputCorrectionEditor facet={facet} />);
  const distributor = screen.getByRole("combobox", { name: "Distributor" });
  expect(distributor).toHaveValue("Example Distributor");
  fireEvent.focus(distributor);
  const list = () => within(screen.getByRole("listbox", { name: "Distributor suggestions" }));
  expect(list().getAllByRole("option")).toHaveLength(965);
  fireEvent.change(distributor, { target: { value: "vInegar" } });
  expect(list().getAllByRole("option")).toHaveLength(1);
  fireEvent.keyDown(distributor, { key: "ArrowDown" });
  fireEvent.keyDown(distributor, { key: "Enter" });
  expect(facet.changeMetadata).toHaveBeenLastCalledWith({ Distributor: "VINEGAR SYNDROME" });
  fireEvent.change(distributor, { target: { value: "" } });
  expect(list().getAllByRole("option")).toHaveLength(965);
  for (const value of ["Custom publisher", "922", ""]) {
    rerender(
      <InputCorrectionEditor
        facet={{
          ...facet,
          view: {
            ...facet.view,
            intent: { ...facet.view.intent, metadata: { Distributor: value } },
          },
        }}
      />,
    );
    expect(distributor).toHaveValue(value);
  }
  fireEvent.click(screen.getByRole("button", { name: "Auto Distributor" }));
  expect(facet.resetCorrection).toHaveBeenLastCalledWith({ field: "metadata.distributor" });
  expect(screen.getByRole("combobox", { name: "Distributor" })).toHaveAttribute(
    "aria-expanded",
    "false",
  );
});

it.each([
  ["Category", "movie", "release_name.category"],
  ["Type", "WEBDL", "release_name.type"],
  ["Source", "Blu-ray", "release_name.source"],
  ["Resolution", "1080p", "release_name.resolution"],
] as const)(
  "%s retains legacy values until selection or Auto and survives remount",
  (key, value, field) => {
    const base = inputFacet();
    const facet: InputFacet = {
      ...base,
      view: { ...base.view, intent: { ...base.view.intent, releaseName: { [key]: "Legacy" } } },
    };
    const { rerender, unmount } = render(<InputCorrectionEditor facet={facet} />);
    const choice = screen.getByRole("combobox", { name: key });
    expect(choice).toHaveValue("Legacy");
    expect(
      within(choice).getByRole("option", { name: /Unsupported current value/ }),
    ).toBeDisabled();
    expect(facet.changeReleaseName).not.toHaveBeenCalled();
    fireEvent.change(choice, { target: { value } });
    expect(facet.changeReleaseName).toHaveBeenLastCalledWith({ [key]: value });
    fireEvent.click(screen.getByRole("button", { name: `Auto ${key}` }));
    expect(facet.resetCorrection).toHaveBeenCalledExactlyOnceWith({ field });
    expect(facet.changeReleaseName).toHaveBeenCalledTimes(1);
    vi.mocked(facet.changeReleaseName).mockClear();
    rerender(<InputCorrectionEditor facet={base} />);
    expect(screen.getByRole("combobox", { name: key })).toHaveValue("");
    expect(
      within(screen.getByRole("combobox", { name: key })).getByRole("option", {
        name: `Choose ${key}`,
      }),
    ).toBeDisabled();
    expect(base.changeReleaseName).not.toHaveBeenCalled();
    unmount();
    render(<InputCorrectionEditor facet={facet} />);
    expect(screen.getByRole("combobox", { name: key })).toHaveValue("Legacy");
    expect(facet.changeReleaseName).not.toHaveBeenCalled();
  },
);

describe("release correction warning summary", () => {
  const reviewFacet = (): InputFacet => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    release.Media.Tracks[0].Role = "programme";
    return {
      ...base,
      view: {
        ...base.view,
        release,
        readiness: {
          id: "review-1",
          workflowId: "workflow-1",
          revision: 1,
          release: { SourcePath: "C:\\media\\Example.mkv", Generation: 1 },
          factInstructions: { id: "facts-1", revision: 1 },
          requirementsFingerprint: "a".repeat(64),
          createdAt: "2026-11-07T00:00:00Z",
          status: "completed",
          fields: [
            {
              key: "origin",
              trackId: release.Media.Tracks[0].ID,
              correctionField: "metadata.track_audio_origins",
              status: "missing",
              disposition: "strict",
              trackerIds: ["ONE", "TWO"],
            },
            {
              key: "genres",
              correctionField: "metadata.genres",
              status: "invalid",
              disposition: "strict",
              message: "Review the release genres.",
            },
          ],
        },
      },
    };
  };

  it.each([
    ["metadata.tvdb_id_only", ["TVDB ID"]],
    ["metadata.tvmaze", ["TVmaze ID"]],
    ["metadata.tmdb_origin_countries", ["TMDB ID"]],
    ["metadata.tvdb_year", ["TVDB ID"]],
    ["metadata.tmdb_title.or.tvdb_title", ["TMDB ID", "TVDB ID"]],
  ])(
    "reaches provider controls for saved %s requirements without a correction reference",
    async (key, labels) => {
      const user = userEvent.setup();
      const base = reviewFacet();
      const facet: InputFacet = {
        ...base,
        view: {
          ...base.view,
          readiness: {
            ...base.view.readiness!,
            fields: [{ key, status: "missing", disposition: "strict" }],
          },
        },
      };
      render(<InputPage facet={facet} {...inputPageProps()} showExternalIDInputUI />);
      for (const label of labels) {
        const action = within(screen.getByRole("alert")).getByRole("button", {
          name: `Review ${label}`,
        });
        expect(action).toBeVisible();
        action.focus();
        await user.keyboard("{Enter}");
        expect(screen.getByLabelText(label)).toHaveFocus();
      }
    },
  );

  it.each([false, true])(
    "keeps unmapped saved requests visible independently with retained review %s",
    (retained) => {
      const base = reviewFacet();
      const poster = {
        key: "metadata.poster",
        status: "missing",
        disposition: "strict",
        message: "Missing required poster artwork.",
      };
      const view = {
        ...base.view,
        ...(retained
          ? {
              release: null,
              readiness: null,
              retainedReview: { release: base.view.release!, fields: [poster] },
            }
          : { readiness: { ...base.view.readiness!, fields: [poster] } }),
      };
      const { rerender } = render(<InputPage facet={{ ...base, view }} {...inputPageProps()} />);
      expect(screen.getByRole("alert")).toHaveTextContent(poster.message);
      expect(within(screen.getByRole("alert")).queryByRole("button")).not.toBeInTheDocument();
      rerender(
        <InputPage
          facet={{
            ...base,
            view: {
              ...base.view,
              readiness: { ...base.view.readiness!, fields: [{ ...poster, status: "ready" }] },
            },
          }}
          {...inputPageProps()}
        />,
      );
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    },
  );

  it("reaches the hardcoded language control for a hardcoded-subtitle request", async () => {
    const user = userEvent.setup();
    const base = reviewFacet();
    render(
      <InputPage
        facet={{
          ...base,
          view: {
            ...base.view,
            readiness: {
              ...base.view.readiness!,
              fields: [
                {
                  key: "metadata.hardcoded_subs",
                  correctionField: "metadata.hardcoded_subs",
                  status: "missing",
                  disposition: "strict",
                },
              ],
            },
          },
        }}
        {...inputPageProps()}
      />,
    );
    await user.click(screen.getByRole("button", { name: "Review Hardcoded subtitle languages" }));
    expect(screen.getByRole("button", { name: "Hardcoded subtitle languages" })).toHaveFocus();
  });

  it("keeps unmatched retained track requests pending without linking a nonexistent control", () => {
    const base = reviewFacet();
    const release = { ...base.view.release!, Media: { ...base.view.release!.Media, Tracks: [] } };
    render(
      <InputPage
        facet={{
          ...base,
          view: {
            ...base.view,
            release,
            readiness: null,
            retainedReview: {
              release: base.view.release!,
              fields: [base.view.readiness!.fields![0]],
            },
          },
        }}
        {...inputPageProps()}
      />,
    );
    expect(screen.getByRole("alert")).toHaveTextContent(
      /track requirements.*awaiting reevaluation/i,
    );
    expect(within(screen.getByRole("alert")).queryByRole("button")).not.toBeInTheDocument();
  });

  it("identifies multiple affected fields outside collapsed details and reaches their controls by keyboard", async () => {
    const user = userEvent.setup();
    const base = reviewFacet();
    // Multiple tracker outcomes for the same control must not duplicate its action.
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        readiness: {
          ...base.view.readiness!,
          fields: [
            ...base.view.readiness!.fields!,
            { ...base.view.readiness!.fields![0], key: "other-origin" },
          ],
        },
      },
    };
    render(<InputPage facet={facet} {...inputPageProps()} />);
    const warning = screen.getByRole("alert");
    const editor = screen.getByText("Edit Release Details").closest("details")!;
    expect(editor).not.toHaveAttribute("open");
    expect(warning).toBeVisible();
    expect(warning).toHaveTextContent(/Refresh metadata/);
    expect(within(warning).getAllByRole("button")).toHaveLength(2);

    const tracks = screen.getByTestId("input-track-coverage");
    tracks.removeAttribute("open");
    const originAction = within(warning).getByRole("button", {
      name: "Review Audio track 1 soundtrack origin",
    });
    originAction.focus();
    await user.keyboard("{Enter}");
    expect(editor).toHaveAttribute("open");
    expect(tracks).toHaveAttribute("open");
    expect(screen.getByLabelText("Audio track 1 soundtrack origin")).toHaveFocus();
    expect(warning).toBeVisible();

    const genresAction = within(warning).getByRole("button", { name: "Review Genres" });
    genresAction.focus();
    await user.keyboard(" ");
    expect(screen.getByLabelText("Genres")).toHaveFocus();
    expect(warning).toBeVisible();
  });

  it("retains saved warnings through drafts, refresh failure and reload, then removes resolved fields independently", () => {
    const facet = reviewFacet();
    const { rerender, unmount } = render(<InputPage facet={facet} {...inputPageProps()} />);
    const draft: InputFacet = {
      ...facet,
      view: {
        ...facet.view,
        correctionDirty: true,
        intent: { ...facet.view.intent, metadata: { Genres: ["Drama"] } },
      },
    };
    rerender(<InputPage facet={draft} {...inputPageProps()} />);
    expect(within(screen.getByRole("alert")).getAllByRole("button")).toHaveLength(2);
    rerender(
      <InputPage
        facet={{ ...draft, view: { ...draft.view, status: "error", error: "Refresh failed" } }}
        {...inputPageProps()}
      />,
    );
    expect(within(screen.getByRole("alert")).getAllByRole("button")).toHaveLength(2);
    const partial: InputFacet = {
      ...facet,
      view: {
        ...facet.view,
        readiness: {
          ...facet.view.readiness!,
          fields: facet.view.readiness!.fields!.map((field) =>
            field.key === "genres" ? { ...field, status: "ready" } : field,
          ),
        },
      },
    };
    rerender(<InputPage facet={partial} {...inputPageProps()} />);
    expect(screen.queryByRole("button", { name: "Review Genres" })).not.toBeInTheDocument();
    expect(within(screen.getByRole("alert")).getAllByRole("button")).toHaveLength(1);
    unmount();
    render(<InputPage facet={partial} {...inputPageProps()} />);
    expect(
      screen.getByRole("button", { name: "Review Audio track 1 soundtrack origin" }),
    ).toBeVisible();
    cleanup();
    render(
      <InputPage
        facet={{ ...partial, view: { ...partial.view, readiness: null } }}
        {...inputPageProps()}
      />,
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("uses retained review only for correction controls while current preparation is unavailable", async () => {
    const user = userEvent.setup();
    const base = reviewFacet();
    const facet: InputFacet = {
      ...base,
      view: {
        ...base.view,
        preview: null,
        release: null,
        readiness: null,
        status: "error",
        retainedReview: { release: base.view.release!, fields: base.view.readiness!.fields },
      },
    };
    render(<InputPage facet={facet} {...inputPageProps()} />);
    const action = within(screen.getByRole("alert")).getByRole("button", {
      name: "Review Audio track 1 soundtrack origin",
    });
    expect(action).toBeVisible();
    expect(screen.getByRole("alert")).toHaveTextContent("Retry metadata");
    await user.click(action);
    expect(screen.getByLabelText("Audio track 1 soundtrack origin")).toHaveFocus();
  });
});

describe("required saved release facts", () => {
  const fields = ["Category", "Type", "Source", "Resolution"] as const;
  const warning = "Required facts missing, please edit release details.";
  const helper = "Review release facts, source options, and selected tracker input.";

  it("does not flag a release before any saved generation exists", () => {
    render(<InputPage facet={readyInputFacet(1)} {...inputPageProps()} />);
    expect(screen.queryByText(warning)).not.toBeInTheDocument();
    expect(screen.getByText(helper)).toBeVisible();
  });

  it.each(fields)(
    "marks only missing saved %s, including whitespace and absent values",
    (field) => {
      const base = readyInputFacet(1);
      const release = preparedRelease();
      const facet: InputFacet = { ...base, view: { ...base.view, release } };
      const { rerender } = render(<InputPage facet={facet} {...inputPageProps()} />);
      fireEvent.click(screen.getByText("Edit Release Details"));
      expect(screen.getByText(helper)).toBeVisible();
      for (const value of [
        "",
        " \t\n",
        undefined,
        ...(field === "Category" ? ["unknown", " UNKNOWN "] : []),
      ]) {
        if (field === "Category") {
          release.Identity.Category = value as typeof release.Identity.Category;
        } else if (field === "Resolution") {
          release.Naming.Resolution = value as string;
        } else {
          release.Media[field] = value as string;
        }
        rerender(<InputPage facet={{ ...facet, view: { ...facet.view } }} {...inputPageProps()} />);
        expect(screen.getByRole("alert")).toHaveTextContent(warning);
        expect(screen.queryByText(helper)).not.toBeInTheDocument();
        for (const name of fields) {
          const control = screen.getByRole("combobox", { name });
          if (name === field) {
            expect(control).toHaveAttribute("aria-invalid", "true");
            expect(control).toHaveAccessibleDescription(
              /Required fact missing from saved metadata\./,
            );
            expect(control).toHaveClass("border-destructive");
          } else {
            expect(control).not.toHaveAttribute("aria-invalid", "true");
          }
        }
      }
    },
  );

  it("uses upload media facts even when naming facts disagree", () => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    release.Media.Type = "";
    release.Media.Source = "";
    const facet: InputFacet = { ...base, view: { ...base.view, release } };
    const { rerender } = render(<InputPage facet={facet} {...inputPageProps()} />);
    fireEvent.click(screen.getByText("Edit Release Details"));
    expect(screen.getByText(warning)).toBeVisible();
    for (const name of ["Type", "Source"]) {
      expect(screen.getByRole("combobox", { name })).toHaveAttribute("aria-invalid", "true");
      expect(screen.getByRole("combobox", { name })).toHaveValue("");
    }
    const complete = preparedRelease();
    complete.Naming.Type = "";
    complete.Naming.Source = "";
    rerender(
      <InputPage
        facet={{ ...facet, view: { ...facet.view, release: complete } }}
        {...inputPageProps()}
      />,
    );
    expect(screen.queryByText(warning)).not.toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Type" })).toHaveValue("ENCODE");
    expect(screen.getByRole("combobox", { name: "Source" })).toHaveValue("BluRay");
    for (const name of ["Type", "Source"]) {
      expect(screen.getByRole("combobox", { name })).not.toHaveAttribute("aria-invalid", "true");
    }
  });

  it("retains missing facts through drafts and failed refresh, clearing only saved corrections", () => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    release.Identity.Category = "unknown";
    release.Media.Type = "";
    release.Media.Source = "";
    release.Naming.Resolution = "";
    const facet: InputFacet = { ...base, view: { ...base.view, release } };
    const { rerender, unmount } = render(<InputPage facet={facet} {...inputPageProps()} />);
    fireEvent.click(screen.getByText("Edit Release Details"));
    for (const name of fields)
      expect(screen.getByRole("combobox", { name })).toHaveAttribute("aria-invalid", "true");

    fireEvent.change(screen.getByRole("combobox", { name: "Source" }), {
      target: { value: "BluRay" },
    });
    expect(facet.changeReleaseName).toHaveBeenCalledWith({ Source: "BluRay" });
    const draft: InputFacet = {
      ...facet,
      view: {
        ...facet.view,
        correctionDirty: true,
        intent: {
          ...facet.view.intent,
          releaseName: { Category: "movie", Type: "ENCODE", Source: "BluRay", Resolution: "1080p" },
        },
      },
    };
    rerender(<InputPage facet={draft} {...inputPageProps()} />);
    for (const name of fields)
      expect(screen.getByRole("combobox", { name })).toHaveAttribute("aria-invalid", "true");
    const failed: InputFacet = {
      ...draft,
      view: { ...draft.view, status: "error", error: "Refresh failed" },
    };
    rerender(<InputPage facet={failed} {...inputPageProps()} />);
    expect(screen.getByText(warning)).toBeVisible();
    for (const name of fields)
      expect(screen.getByRole("combobox", { name })).toHaveAttribute("aria-invalid", "true");

    const partial: InputFacet = {
      ...facet,
      view: {
        ...facet.view,
        release: { ...release, Generation: 2, Media: { ...release.Media, Source: "BluRay" } },
      },
    };
    rerender(<InputPage facet={partial} {...inputPageProps()} />);
    expect(screen.getByText(warning)).toBeVisible();
    expect(screen.getByRole("combobox", { name: "Source" })).not.toHaveAttribute(
      "aria-invalid",
      "true",
    );
    for (const name of ["Category", "Type", "Resolution"])
      expect(screen.getByRole("combobox", { name })).toHaveAttribute("aria-invalid", "true");
    unmount();
    render(<InputPage facet={partial} {...inputPageProps()} />);
    expect(screen.getByText(warning)).toBeVisible();
  });

  it("restores the normal helper when a refreshed saved generation has complete automatic facts", () => {
    const base = readyInputFacet(1);
    const release = preparedRelease();
    release.Media.Source = "";
    const facet: InputFacet = { ...base, view: { ...base.view, release } };
    const { rerender } = render(<InputPage facet={facet} {...inputPageProps()} />);
    expect(screen.getByText(warning)).toBeVisible();
    rerender(
      <InputPage
        facet={{
          ...facet,
          view: { ...facet.view, release: { ...preparedRelease(), Generation: 2 } },
        }}
        {...inputPageProps()}
      />,
    );
    expect(screen.getByText(helper)).toBeVisible();
    expect(screen.queryByText(warning)).not.toBeInTheDocument();
    fireEvent.click(screen.getByText("Edit Release Details"));
    for (const name of fields)
      expect(screen.getByRole("combobox", { name })).not.toHaveAttribute("aria-invalid", "true");
  });
});

it("keeps repeated track help independent without changing corrections or preparing Input", async () => {
  const user = userEvent.setup();
  const base = readyInputFacet(1);
  const release = preparedRelease();
  const first = release.Media.Tracks[0]!;
  release.Media.Tracks = [first, { ...first, ID: "audio:resource-2:1", ResourceID: "resource-2" }];
  const facet: InputFacet = { ...base, view: { ...base.view, release } };
  render(<InputCorrectionEditor facet={facet} />);
  fireEvent.click(screen.getByText("Inspected tracks", { exact: true }));
  const controls = screen.getAllByRole("textbox", { name: "Audio track 1 languages" });
  expect(controls).toHaveLength(2);
  const descriptions = controls.map((control) => control.getAttribute("aria-describedby"));
  expect(new Set(descriptions).size).toBe(2);
  for (const control of controls) {
    expect(control).toHaveAccessibleDescription(/this inspected track only/);
  }
  const helps = screen.getAllByRole("button", { name: "Help for Audio track 1 languages" });
  await user.pointer([
    { keys: "[TouchA>]", target: helps[1] },
    { keys: "[/TouchA]", target: helps[1] },
  ]);
  expect(screen.getByRole("tooltip")).toHaveTextContent("bound to its track manifest");
  expect(helps[0]).toHaveAttribute("aria-expanded", "false");
  await user.keyboard("{Escape}");
  expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  expect(controls[1]).toHaveAccessibleDescription(/this inspected track only/);
  expect(facet.changeMetadata).not.toHaveBeenCalled();
  expect(facet.resetCorrection).not.toHaveBeenCalled();
  expect(facet.prepareSource).not.toHaveBeenCalled();
});
