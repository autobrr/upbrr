// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import type {
  BlurayDetailRequest,
  BluraySelection,
  MediaFileFacts,
  ScreenshotProcessing,
  SubtitleLanguageCoverage,
  TrackAudioOrigin,
  TrackAudioOriginCorrection,
} from "./api/generated/release-workflow";

/** Editable identity projection derived from the canonical prepared release. */
export type ExternalIdentityDraft = {
  TMDBID: number;
  IMDBID: number;
  TVDBID: number;
  TVmazeID: number;
  /** Canonical anime identifier used for MAL and MAL/AniList-compatible tracker fields. */
  MALID: number;
  Category: string;
  /** Resolver source labels for each provider ID, such as tracker, mediainfo, tmdb, or scene. */
  SourceTMDB: string;
  SourceIMDB: string;
  SourceTVDB: string;
  SourceTVmaze: string;
  /** Resolver source label for MALID. */
  SourceMAL: string;
};

export type IdentityDependency = {
  ID: number;
  TMDBID: number;
  IMDBID: number;
  TVDBID: number;
  TVmazeID: number;
  MALID: number;
};

export type IdentityDependencySet = {
  TMDB: IdentityDependency;
  IMDB: IdentityDependency;
  TVDB: IdentityDependency;
  TVmaze: IdentityDependency;
  MAL: IdentityDependency;
};

export type ExternalIdentity = {
  SourcePath: string;
  Generation: number;
  TMDBID: number;
  IMDBID: number;
  TVDBID: number;
  TVmazeID: number;
  MALID: number;
  Category: "unknown" | "movie" | "tv" | string;
  Provenance: Record<string, string>;
  Overrides: Record<string, string>;
  Conflict: "none" | "unverified" | string;
  Resolution: {
    SourceFingerprint: string;
    IntentFingerprint: string;
    ContractVersion: string;
  };
  Dependencies: IdentityDependencySet;
  ResolvedAt: string;
};

/** Exact identity for one immutable prepared-release generation. */
export type ReleaseRef = {
  SourcePath: string;
  Generation: number;
};

export type OperationKind =
  | "unknown"
  | "preparation"
  | "duplicate_check"
  | "dry_run"
  | "upload_dry_run"
  | "upload_execute"
  | "media"
  | "description"
  | "image_hosting"
  | "analyze_audio";

export type OperationFailure = {
  Code: string;
  Operation: OperationKind;
  Message: string;
  Recovery: string;
};

export type SourceScopedMetadata = {
  IdentityCandidates?: ExternalIdentityCandidate[];
  SourcePath: string;
  Generation: number;
  TMDB?: TMDBMetadata | null;
  IMDB?: IMDBMetadata | null;
  TVDB?: TVDBMetadata | null;
  TVmaze?: TVmazeMetadata | null;
  AniList?: AniListMetadata | null;
  Bluray?: BlurayMetadata | null;
  UpdatedAt: string;
};

export type SourceManifestEntry = {
  Path: string;
  Type: "unknown" | "file" | "directory" | "playlist" | string;
  Size: number;
  ModifiedAt: string;
  Disc: string;
  DiscID: string;
  Playlist: string;
};

export type SourceManifest = {
  SourcePath: string;
  Size: number;
  Entries: SourceManifestEntry[];
  SelectedPlaylists: PlaylistInfo[];
  Classification: { DiscType: string; DiscCount: number; Container: string; MediaType: string };
};

export type FactProvenance = "automatic" | "manual" | "manual_empty" | string;

export type ReleaseNamePresentation = {
  Version: string;
  OmitAlternateTitle: boolean;
  OmitYear: boolean;
  OmitSeasonEpisode: boolean;
  UseDailyDate: boolean;
};

export type NamingFacts = {
  Version: string;
  Filename: string;
  ReleaseName: string;
  NamePresentation: ReleaseNamePresentation;
  NameWithoutTag: string;
  CleanName: string;
  Tag: string;
  Type: string;
  Artist: string;
  Title: string;
  Subtitle: string;
  AlternateTitle: string;
  OriginalTitle: string;
  Genres: string[];
  TitleProvenance: FactProvenance;
  AlternateTitleProvenance: FactProvenance;
  OriginalTitleProvenance: FactProvenance;
  GenresProvenance: FactProvenance;
  YearProvenance: FactProvenance;
  Year: number;
  Month: number;
  Day: number;
  Source: string;
  Resolution: string;
  Codecs: string[];
  Audio: string[];
  HDR: string[];
  Extension: string;
  Languages: string[];
  Site: string;
  Genre: string;
  Channels: string;
  Collection: string;
  Region: string;
  Size: string;
  Group: string;
  Disc: string;
  EditionSet: string;
  Cuts: string[];
  Presentations: string[];
  Editions: string[];
  Other: string[];
  Scene: boolean;
  SceneName: string;
  Personal: boolean;
};

/** Pack identity and included members; complete evidence does not prove a complete season. */
export type EpisodeCoverage = {
  SeasonKnown?: boolean;
  CompleteSeason?: boolean;
  Part: string;
  Episodes: number[];
  Status: string;
};

export type EpisodeFacts = {
  Coverage?: EpisodeCoverage;
  MultipleEpisodes: boolean;
  Season: number;
  Episode: number;
  SeasonLabel: string;
  EpisodeLabel: string;
  DailyDate: string;
  Pack: boolean;
  Title: string;
  Overview: string;
  Year: number;
  AiredDate: string;
  AirDays: string[];
  AirTime: string;
  AirTimezone: string;
  AirTimezoneSource: string;
  DateMatched: boolean;
};

export type MediaFacts = {
  MediaFileFacts?: MediaFileFacts;
  AudioLanguages: string[];
  SubtitleLanguages: string[];
  TrackAudioLanguages: string[];
  TrackSubtitleLanguages: string[];
  Tracks: MediaTrackFacts[];
  TrackCoverageComplete: boolean;
  AudioLanguagesProvenance: FactProvenance;
  SubtitleLanguagesProvenance: FactProvenance;
  HardcodedSubs: boolean;
  HardcodedSubtitleLanguages: string[];
  HardcodedSubtitleCoverage?: readonly SubtitleLanguageCoverage[];
  HardcodedSubsProvenance: FactProvenance;
  HardcodedSubtitleLanguagesProvenance: FactProvenance;
  OriginalLanguage: string;
  OriginalLanguageProvenance: FactProvenance;
  DistributorProvenance: FactProvenance;
  Container: string;
  Audio: string;
  Channels: string;
  Commentary: boolean;
  ThreeD: string;
  Source: string;
  Type: string;
  UHD: string;
  HDR: string;
  Distributor: string;
  Region: string;
  VideoCodec: string;
  VideoEncode: string;
  HasEncodeSettings: boolean;
  BitDepth: string;
  ReleaseFeatures?: Array<
    | "hybrid"
    | "restoration"
    | "remaster"
    | "two_disc_set"
    | "4k_restoration"
    | "4k_remaster"
    | "extras"
    | "2d_3d_edition"
    | "3d_anaglyph"
    | "3d_full_sbs"
    | "3d_half_ou"
    | "3d_half_sbs"
  >;
  EditionSet: string;
  Cut: string;
  Presentation: string;
  Edition: string;
  Repack: string;
  WebDV: boolean;
  StreamOptimized: number;
  Service: string;
  ServiceLongName: string;
  MediaInfoUniqueID: string;
  Anime: boolean;
};

export type MediaTrackFacts = {
  ID: string;
  BitDepth?: number;
  ChannelsKnown?: boolean;
  DiscID?: string;
  PlaylistID?: string;
  BitrateBitsPerSecond?: number;
  Hidden?: boolean;
  Kind: "audio" | "subtitle" | string;
  ResourceID: string;
  ManifestFingerprint: string;
  NativeID: string;
  Ordinal: number;
  DetectedLanguages: string[];
  Languages: string[];
  LanguageProvenance: FactProvenance;
  Role?: string;
  AudioOrigin?: TrackAudioOrigin;
  AudioOriginProvenance?: FactProvenance;
  Default: boolean;
  Commentary: boolean;
};

export type DiscFacts = {
  Type: string;
  Summary: string;
  DurationSeconds: number;
  PlaylistCount: number;
  DVDVOBSet: string;
};

export type PreparedRelease = {
  Generation: number;
  Compatibility: {
    SourceFingerprint: string;
    FactInstructionFingerprint: string;
    PolicyFingerprint: string;
    ContractVersion: string;
  };
  Source: SourceManifest;
  Naming: NamingFacts;
  Episode: EpisodeFacts;
  Media: MediaFacts;
  Disc: DiscFacts;
  Identity: ExternalIdentity;
  ProviderMetadata: SourceScopedMetadata;
  Assessments: {
    MediaInfoUniqueID: "unknown" | "not_applicable" | "present" | "missing" | string;
    MediaInfoEncodeSettings: "unknown" | "not_applicable" | "present" | "missing" | string;
    Naming: {
      Status: "unknown" | "complete" | "incomplete" | string;
      Missing: string[];
    };
  };
  PreparedAt: string;
};

export type TrackLanguageCorrection = Readonly<{
  trackId: string;
  languages: readonly string[];
  manifestFingerprint: string;
}>;

export type PrepareInput = {
  SourcePath: string;
  Intent: "preview" | "duplicate_check" | "media" | "description" | "dry_run" | "upload" | string;
  Instructions: {
    Identity: ExternalIDOverrides;
    Category?: string | null;
    ReleaseName: ReleaseNameOverrides;
    Metadata?: {
      Distributor?: string | null;
      OriginalLanguage?: string | null;
      PersonalRelease?: boolean | null;
      Commentary?: boolean | null;
      WebDV?: boolean | null;
      StreamOptimized?: boolean | null;
      Anime?: boolean | null;
      Title?: string | null;
      AlternateTitle?: string | null;
      OriginalTitle?: string | null;
      Genres?: readonly string[] | null;
      AudioLanguages?: readonly string[] | null;
      SubtitleLanguages?: readonly string[] | null;
      HardcodedSubs?: boolean | null;
      HardcodedSubtitleLanguages?: readonly string[] | null;
      TrackLanguages?: readonly TrackLanguageCorrection[];
      TrackAudioOrigins?: readonly TrackAudioOriginCorrection[];
    };
    SourceLookup: string;
    Bluray?: BluraySelection | null;
    Playlist: PlaylistInstruction;
    TrackerIDs?: Record<string, string>;
  };
  Policy: {
    KeepFolder: boolean;
    IncludeSRT?: boolean;
    KeepImages?: boolean;
    OnlyID: boolean;
  };
  Search?: { Skip: boolean; Client?: string | null };
  Controls?: {
    Interaction: "interactive" | "unattended" | "unattended_confirm";
    CaptureHDRMetadata?: boolean;
    BlurayDetails?: BlurayDetailRequest;
    ConfirmBDMVRescan: boolean;
    ForceRecheck?: boolean | null;
  };
  Force: boolean;
};

export type PlaylistInstruction = {
  Set: boolean;
  Selected: string[];
  UseAll: boolean;
};

export type PrepareResult = {
  Release: PreparedRelease;
  Diagnostics: PreparationDiagnostic[];
};

export type PreparationDiagnostic = {
  Code: string;
  Severity: "info" | "warning" | string;
  Message: string;
  Candidates: ExternalIdentityCandidate[];
};

/** External ID overrides use null/undefined for untouched fields and 0 for an explicit clear. */
export type ExternalIDOverrides = {
  TMDBID?: number | null;
  IMDBID?: number | null;
  TVDBID?: number | null;
  TVmazeID?: number | null;
  /** Canonical MAL/AniList-compatible anime identifier override. */
  MALID?: number | null;
  KeepTMDB?: boolean | null;
  KeepIMDB?: boolean | null;
  KeepTVDB?: boolean | null;
  KeepTVmaze?: boolean | null;
  KeepMAL?: boolean | null;
};

export type ReleaseNameOverrides = {
  /** Null restores detection; false clears effective 3D. */
  ThreeD?: boolean | null;
  Category?: string | null;
  Type?: string | null;
  Source?: string | null;
  Resolution?: string | null;
  Tag?: string | null;
  Service?: string | null;
  Edition?: string | null;
  /** Null restores automatic presentation; an empty string explicitly removes it. */
  Presentation?: string | null;
  /** Null restores automatic features; an empty list explicitly removes them. */
  ReleaseFeatures?: readonly string[] | null;
  Repack?: string | null;
  Season?: string | null;
  Episode?: string | null;
  EpisodeTitle?: string | null;
  ManualYear?: number | null;
  ManualDate?: string | null;
  UseSeasonEpisode?: boolean | null;
  NoSeason?: boolean | null;
  NoYear?: boolean | null;
  NoAKA?: boolean | null;
  NoTag?: boolean | null;
  NoEpisodeTitle?: boolean | null;
  NoDistributor?: boolean | null;
  NoEdition?: boolean | null;
  NoDub?: boolean | null;
  NoDual?: boolean | null;
  DualAudio?: boolean | null;
  Region?: string | null;
};

export type ExternalIDInfo = {
  Provider: string;
  ID: number;
  Source: string;
};

export type ExternalIdentityCandidate = {
  Provider: string;
  ID: number;
  Title: string;
  OriginalTitle: string;
  Year: number;
  Category: string;
  MediaType: string;
  Overview: string;
  PosterURL: string;
  Similarity: number;
  Directors?: string[];
  Cast?: string[];
  CastSource?: string;
  RuntimeMinutes?: number;
  RuntimeKind?: string;
  DetailsStatus?: string;
};

/** Read-only provider inspection with submitted and effective request provenance. */
export type ProviderSearchResult = {
  Query: string;
  Category: string;
  Providers: {
    Provider: string;
    Query: string;
    Year: number;
    Category: string;
    Status: string;
    Filters?: Record<string, string>;
    Candidates: ExternalIdentityCandidate[];
  }[];
};

export type TMDBCompany = {
  ID: number;
  Name: string;
  LogoPath: string;
  OriginCountry: string;
};

export type TMDBCountry = {
  ISO3166: string;
  Name: string;
};

export type TMDBNetwork = {
  ID: number;
  Name: string;
  LogoPath: string;
  OriginCountry: string;
};

export type TMDBMetadata = {
  TMDBID: number;
  IMDBID: number;
  TVDBID: number;
  Category: string;
  Title: string;
  OriginalTitle: string;
  Year: number;
  ReleaseDate: string;
  FirstAirDate: string;
  LastAirDate: string;
  OriginCountry: string[];
  OriginalLanguage: string;
  SpokenLanguages?: string[];
  Overview: string;
  Poster: string;
  TMDBPosterPath: string;
  Logo: string;
  LogoLookupAttempted: boolean;
  TMDBLogo: string;
  Backdrop: string;
  TMDBType: string;
  Runtime: number;
  Genres: string;
  GenreIDs: string;
  Creators: string[];
  Directors: string[];
  Cast: string[];
  MALID: number;
  Anime: boolean;
  Demographic: string;
  RetrievedAKA: string;
  Keywords: string;
  /** Maps TMDB translation language keys, such as "de" or "pt-BR", to localized titles. */
  LocalizedTitles: Record<string, string>;
  YouTube: string;
  Certification: string;
  ProductionCompanies: TMDBCompany[];
  ProductionCountries: TMDBCountry[];
  Networks: TMDBNetwork[];
  IMDbMismatch: boolean;
  MismatchedIMDbID: number;
};

export type IMDBPerson = {
  ID: string;
  Name: string;
};

export type IMDBEditionDetail = {
  DisplayName: string;
  Seconds: number;
  Minutes: number;
  Attributes: string[];
};

export type IMDBAKA = {
  Title: string;
  Country: string;
  Language: string;
  Attributes: string[];
};

export type IMDBReleaseDate = {
  Year: number;
  Month: number;
  Day: number;
};

export type IMDBEpisode = {
  ID: string;
  Title: string;
  ReleaseYear: number;
  ReleaseDate: IMDBReleaseDate;
  Season: number;
  /** Whether the provider supplied a season number, including zero. */
  SeasonKnown: boolean;
  EpisodeText: string;
};

export type IMDBSeasonSummary = {
  Season: number;
  Year: number;
  YearRange: string;
};

export type IMDBMetadata = {
  IMDBID: number;
  IMDbIDText: string;
  IMDbURL: string;
  Title: string;
  Year: number;
  EndYear: number;
  AKA: string;
  Type: string;
  Plot: string;
  Rating: number;
  RatingCount: number;
  RatingText: string;
  RuntimeMinutes: number;
  RuntimeText: string;
  Genres: string;
  Country: string;
  CountryList: string;
  Cover: string;
  Directors: IMDBPerson[];
  Creators: IMDBPerson[];
  Writers: IMDBPerson[];
  Stars: IMDBPerson[];
  Editions: string[];
  EditionDetails: Record<string, IMDBEditionDetail>;
  Akas: IMDBAKA[];
  Episodes: IMDBEpisode[];
  SeasonsSummary: IMDBSeasonSummary[];
  SoundMixes: string[];
  TVYear: number;
  OriginalLanguage: string;
  SpokenLanguages?: string[];
};

export type TVDBMetadata = {
  TVDBID: number;
  Name: string;
  NameEnglish: string;
  Overview: string;
  OverviewEnglish: string;
  FirstAired: string;
  Year: number;
  /** True when Year is naming-eligible for TV release names. */
  YearFromAlias: boolean;
  /** TVDB source used for Year, such as first_aired, translation_name, translation_alias, extended_alias, or slug. */
  YearSource: string;
  /** "high" for explicit title or alias years; "low" for guarded slug-derived naming years. */
  YearConfidence: string;
  Type: string;
  Status: string;
  Network: string;
  OriginalCountry: string;
  OriginalLanguage: string;
  HasEnglish: boolean;
  Genres: string;
  Poster: string;
  PosterThumbnail: string;
  PosterThumbnailLookupAttempted: boolean;
  Aliases: string[];
  EpisodeSeason: number;
  /** Whether the selected episode's season was supplied by TVDB, including zero. */
  EpisodeSeasonKnown: boolean;
  EpisodeNumber: number;
  EpisodeName: string;
  EpisodeNameEnglish: string;
  EpisodeOverview: string;
  EpisodeOverviewEnglish: string;
  EpisodeAired: string;
  /** Selected episode image URL when TVDB returned one. */
  EpisodeImage: string;
  /** Fetched TVDB episode entries, usually for the selected season. */
  Episodes: TVDBEpisodeMetadata[];
};

/** One TVDB episode entry used by tracker descriptions. */
export type TVDBEpisodeMetadata = {
  ID: number;
  SeasonNumber: number;
  EpisodeNumber: number;
  EpisodeName: string;
  EpisodeNameEnglish: string;
  EpisodeOverview: string;
  EpisodeOverviewEnglish: string;
  /** TVDB air date string used in tracker descriptions. */
  EpisodeAired: string;
  /** Episode image URL when TVDB returned one. */
  EpisodeImage: string;
};

export type TVmazeMetadata = {
  TVmazeID: number;
  Name: string;
  Premiered: string;
  Ended: string;
  Summary: string;
  Status: string;
  Type: string;
  Language: string;
  Genres: string;
  Runtime: number;
  AverageRuntime: number;
  Rating: number;
  Weight: number;
  OfficialSite: string;
  Country: string;
  Network: string;
  NetworkCountry: string;
  NetworkLogo: string;
  WebChannel: string;
  WebCountry: string;
  WebLogo: string;
  Poster: string;
  PosterMedium: string;
  Backdrop: string;
  BackdropMedium: string;
  BackdropLookupAttempted: boolean;
  IMDBID: number;
  TVDBID: number;
};

/** AniList media tag shown in the MAL/AniList preview. */
export type AniListTag = {
  Name: string;
  /** AniList tag relevance percentage from 0 to 100. */
  Rank: number;
  Category: string;
  /** Adult/spoiler markers used to hide sensitive tag labels in preview UI. */
  IsAdult: boolean;
  IsGeneralSpoiler: boolean;
  IsMediaSpoiler: boolean;
};

/** Studio attached to an AniList media entry. */
export type AniListStudio = {
  ID: number;
  Name: string;
  /** AniList studio page URL. */
  SiteURL: string;
};

/** Trailer reference returned by AniList. */
export type AniListTrailer = {
  ID: string;
  Site: string;
  /** Provider thumbnail URL when AniList supplies one. */
  Thumbnail: string;
};

/** Next scheduled episode for an airing AniList media entry. */
export type AniListAiringEpisode = {
  /** Unix timestamp in seconds. */
  AiringAt: number;
  /** Seconds from AniList's response time until AiringAt. */
  TimeUntilAiring: number;
  Episode: number;
};

/** Public provider or official link attached to AniList media. */
export type AniListExternalLink = {
  Site: string;
  /** Public provider or official URL. */
  URL: string;
  Type: string;
  Language: string;
};

/**
 * AniList media snapshot used by the MAL/AniList metadata preview.
 *
 * Mirrors the shared Go API contract: date strings preserve AniList
 * fuzzy-date precision, score fields are 0-100 percentages, and airing
 * timestamps are Unix seconds.
 */
export type AniListMetadata = {
  /** AniList media ID used in AniList URLs. */
  AniListID: number;
  /** MyAnimeList media ID used as upbrr's canonical anime ID. */
  MALID: number;
  /** Canonical AniList media page URL. */
  SiteURL: string;
  /** Localized AniList title variants. */
  TitleRomaji: string;
  TitleEnglish: string;
  TitleNative: string;
  TitleUserPreferred: string;
  /** Plain-text media description from AniList. */
  Description: string;
  /** AniList enum value such as TV, MOVIE, or OVA. */
  Format: string;
  /** AniList enum value such as FINISHED or RELEASING. */
  Status: string;
  /** YYYY, YYYY-MM, or YYYY-MM-DD depending on AniList precision. */
  StartDate: string;
  /** YYYY, YYYY-MM, or YYYY-MM-DD depending on AniList precision. */
  EndDate: string;
  /** AniList season enum such as WINTER or SPRING. */
  Season: string;
  SeasonYear: number;
  Episodes: number;
  /** Average episode duration in minutes. */
  Duration: number;
  CountryOfOrigin: string;
  /** AniList source enum such as MANGA, ORIGINAL, or LIGHT_NOVEL. */
  Source: string;
  /** AniList image URLs and dominant cover color. */
  CoverExtraLarge: string;
  CoverLarge: string;
  CoverMedium: string;
  CoverColor: string;
  BannerImage: string;
  Genres: string[];
  Synonyms: string[];
  /** AniList percentage score from 0 to 100. */
  AverageScore: number;
  /** AniList percentage score from 0 to 100. */
  MeanScore: number;
  Popularity: number;
  Favourites: number;
  IsAdult: boolean;
  /** Includes adult/spoiler markers so the UI can filter sensitive tags. */
  Tags: AniListTag[];
  Studios: AniListStudio[];
  Trailer: AniListTrailer;
  NextAiringEpisode: AniListAiringEpisode;
  ExternalLinks: AniListExternalLink[];
};

export type WebAuthStatus = {
  path: string;
  exists: boolean;
  usable: boolean;
  canCreate: boolean;
  username: string;
  allowUnencryptedExport: boolean;
  browseRoot: string;
  allowUnrestrictedBrowse: boolean;
  encryptionEnabled: boolean;
  message: string;
};

/** Running build metadata plus path-free DVD menu capability diagnostics. */
export type ApplicationInfo = {
  version: string;
  buildIdentifier: string;
  /** Embedded VCS commit time in RFC3339 UTC, or empty when unavailable. */
  buildTime: string;
  /** Linked autobrr modules; empty when module build metadata is unavailable. */
  dependencies: Array<{
    path: string;
    /** Display label, including replacement details without local filesystem paths. */
    version: string;
  }>;
  goVersion: string;
  goos: string;
  goarch: string;
  uptime: string;
  uptimeSeconds: number;
  /** Pure-Go engine and FFmpeg dvdvideo probe metadata. */
  dvdMenuEngine: DVDMenuEngineInfo;
  /** Stable capability state shown by settings diagnostics. */
  dvdMenuCapabilityStatus: "available" | "incompatible" | "unavailable";
  /** User-facing reason for dvdMenuCapabilityStatus. */
  dvdMenuCapabilityMessage: string;
  /** Present only when the process enforces live-testing restrictions. */
  testRuntime?: {
    mode: "live_test";
    runId: string;
    trackerSubmissionAllowed: false;
    clientMutationAllowed: false;
    imageUploadsRequireJournal: true;
    imageUploadLimit: number;
    trackerSubmission: LiveTestEffectCounts;
    clientMutation: LiveTestEffectCounts;
  };
};

type LiveTestEffectCounts = {
  requestsDenied: number;
  mutationCallsDenied: number;
  remoteCallsStarted: number;
  remoteCallsSucceeded: number;
};

/** Tracker auth support metadata returned by the WebUI API. */
export type TrackerAuthCapability = {
  /** Normalized tracker code used in tracker auth API calls. */
  trackerID: string;
  displayName: string;
  /** Compact capability label such as "cookies", "credential_login", or "api_key_cookies_login". */
  authKind: string;
  supportsCookieFile: boolean;
  supportsLogin: boolean;
  supportsAutoLogin: boolean;
  supportsTOTP: boolean;
  supportsManual2FA: boolean;
  /** Whether Check Auth can execute a tracker-owned remote resolver. */
  supportsRemoteValidation: boolean;
  requiresAPIKey: boolean;
  requiresPasskey: boolean;
  /** Optional tracker-specific UI notes; the Go API may serialize a nil slice as null. */
  notes?: string[] | null;
};

/**
 * Current tracker auth state returned after status, import, login, validation,
 * 2FA, or delete actions.
 *
 * Mirrors the shared Go API contract; browser routes should
 * preserve every field so WebUI surfaces show the same status and remediation.
 */
export type TrackerAuthStatus = {
  trackerID: string;
  displayName: string;
  /** Backend state string such as "configured", "has_cookies", or "login_required". */
  state: string;
  cookieCount: number;
  /** RFC3339 UTC timestamp generated when the backend evaluated the status. */
  lastCheckedAt: string;
  /** Redacted failure detail from the most recent local or remote auth check. */
  lastError: string;
  encryptedStorage: boolean;
  needs2FA: boolean;
  /** Opaque manual-2FA continuation token; empty unless needs2FA is true. */
  challengeID: string;
  /** Stable user-facing status summary or next step. */
  message: string;
};

/** Optional login data for tracker auth flows. */
export type TrackerAuthLoginRequest = {
  /** One-time 2FA code for adapters that accept it during login. */
  code?: string;
};

export type IdentityProvider = "tmdb" | "imdb" | "tvdb" | "tvmaze" | "mal";

export type ProviderDisplaySummary = {
  Title: string;
  OriginalTitle: string;
  Year: number;
  Overview: string;
  PosterURL: string;
  BackdropURL: string;
  Category: string;
  Date: string;
  EndDate: string;
  OriginalLanguage: string;
  MediaType: string;
  RuntimeMinutes: number;
  Genres: string;
  Keywords: string;
  TrailerURL: string;
  Rating: number;
  RatingCount: number;
  Country: string;
};

type ProviderDisplayBase = {
  ID: number;
  DisplayID: string;
  URL: string;
  Provenance: string;
  SummaryAvailable: boolean;
  Summary: ProviderDisplaySummary;
};

/** Canonical prepared-release display entry with one provider-matched detail payload. */
export type ProviderDisplay =
  | (ProviderDisplayBase & { Provider: "tmdb"; Details: { TMDB: TMDBMetadata } })
  | (ProviderDisplayBase & { Provider: "imdb"; Details: { IMDB: IMDBMetadata } })
  | (ProviderDisplayBase & { Provider: "tvdb"; Details: { TVDB: TVDBMetadata } })
  | (ProviderDisplayBase & { Provider: "tvmaze"; Details: { TVmaze: TVmazeMetadata } })
  | (ProviderDisplayBase & { Provider: "mal"; Details: { AniList: AniListMetadata } });

export type PreparedReleaseDisplay = {
  comparisonSourceCapabilities?: import("./api/generated/release-workflow").ComparisonSourceCapabilities;
  /** Client torrents grouped by file-size agreement with the selected source. */
  clientTorrents?: import("./api/generated/release-workflow").ClientTorrentSources | null;
  /** Available TVDB naming data owns TV year even when no qualifier is selected. */
  TVDBNamingAvailable?: boolean;
  CanKeepFolder?: boolean;
  Commentary?: boolean;
  ReleaseName: string;
  Providers: ProviderDisplay[];
  TrackerData?: TrackerPreview[];
  MediaInfoHTML?: string;
};

export type BlurayImage = {
  Kind: string;
  URL: string;
  PreviewURL: string;
};

export type BluraySpecs = {
  Video: {
    Codec: string;
    Resolution: string;
  };
  Audio: string[];
  Subtitles: string[];
  Discs: {
    Type: string;
    Count: number;
    Format: string;
  };
  Playback: {
    Region: string;
    RegionNotes: string;
  };
};

export type BlurayReleaseCandidate = {
  DetailsStatus?: string;
  /** Edition-specific YYYY-MM-DD calendar date; empty when unavailable. */
  ReleaseDate: string;
  ReleaseID: string;
  ProductID: string;
  MovieTitle: string;
  MovieYear: string;
  Title: string;
  URL: string;
  Price: string;
  Publisher: string;
  Country: string;
  Region: string;
  Score: number;
  Accepted: boolean;
  Warnings: string[];
  MatchNotes: string[];
  Specs: BluraySpecs;
  CoverImages: BlurayImage[];
  GenericDisc: boolean;
  SpecsMissing: boolean;
};

export type BlurayMetadata = {
  SourcePath: string;
  /** Recognized release country limiting Candidates; empty means unrestricted. */
  Country: string;
  IMDBID: number;
  SearchURL: string;
  SelectedReleaseID: string;
  SelectedURL: string;
  AutoSelected: boolean;
  SelectionReason: string;
  BestScore: number;
  Threshold: number;
  Candidates: BlurayReleaseCandidate[];
  UpdatedAt: string;
};

export type TrackerPreview = {
  Tracker: string;
  TrackerID: string;
  TorrentURL: string;
  InfoHash: string;
  TMDBID: number;
  IMDBID: number;
  TVDBID: number;
  MALID: number;
  Category: string;
  Description: string;
  DescriptionHTML: string;
  ImageURLs: string[];
  ImagePreviews?: Record<string, string>;
  Filename: string;
  Matched: boolean;
  UpdatedAt: string;
};

/** Upload rule failure attached to a tracker before dupe checking or upload. */
export type RuleFailure = {
  /** Backend-owned opt-in for non-submitting debug eligibility checks. */
  debugBypass?: boolean;
  /** Opaque identity of the evidence bound to this warning. */
  evidenceFingerprint?: string;
  Rule: string;
  Reason: string;
  /** Empty legacy values are waivable; unknown non-empty values fail closed. */
  Disposition?: "advisory" | "waivable" | "strict" | string;
  /** Completeness of the backend evidence supporting this rule result. */
  evidenceStatus?: "complete" | "partial" | "unavailable" | "contradictory" | string;
};

export type DupeEntry = {
  Name: string;
  SizeBytes: number;
  SizeKnown: boolean;
  SizeText: string;
  Files: string[];
  FileCount: number;
  Trumpable: boolean;
  Link: string;
  Download: string;
  Flags: string[];
  ID: string;
  Type: string;
  Res: string;
  Internal: boolean;
  BDInfo: string;
  Description: string;
};

export type DupeEpisodeMatch = {
  ID: string;
  Name: string;
  Link: string;
  Tracker: string;
  Internal: boolean;
};

export type DupeMatch = {
  FilenameMatch: string;
  FileCountMatch: number;
  SizeMatch: string;
  TrumpableID: string;
  MatchedID: string;
  MatchedName: string;
  MatchedLink: string;
  MatchedDownload: string;
  MatchedReason: string;
  SeasonPackExists: boolean;
  SeasonPackName: string;
  SeasonPackLink: string;
  SeasonPackID: string;
  SeasonPackContainsEpisode: boolean;
  MatchedEpisodeIDs: DupeEpisodeMatch[];
};

/**
 * Duplicate-search outcome for one tracker. Raw contains tracker results before
 * filtering, Filtered contains blocking matches, and skipped or failed checks
 * carry Status plus SkipReason or Error. SkipCode exposes a stable
 * backend skip metadata for typed UI callers.
 */
export type DupeCheckResult = {
  Tracker: string;
  CanonicalReleaseName: string;
  UploadReleaseName: string;
  ProjectionFingerprint: string;
  CriteriaFingerprint: string;
  ProjectionStatus: string;
  Raw: DupeEntry[];
  Filtered: DupeEntry[];
  HasDupes: boolean;
  ContentFail: boolean;
  Match: DupeMatch;
  Notes: string[];
  Skipped: boolean;
  SkipReason: string;
  /** Stable machine-readable skip reason emitted by the backend. */
  SkipCode: string;
  /** Upload rule keys that produced a rule-failure skip. */
  Status: string;
  Error: string;
  CheckedAt: string;
};

export type DupeCheckSummary = {
  SourcePath: string;
  Results: DupeCheckResult[];
  Notes: string[];
};

export type MetadataPreview = {
  SourcePath: string;
  TrackerName: string;
  ReleaseName: string;
  ReleaseNameOverrides: ReleaseNameOverrides;
  Release: ReleaseRef;
  Identity: ExternalIdentity;
  Display: PreparedReleaseDisplay;
  Bluray?: BlurayMetadata | null;
  Diagnostics: PreparationDiagnostic[];
  TrackerData: TrackerPreview[];
  /** Preview-time upload rule failures keyed by normalized tracker code. */
  TrackerRuleFailures?: Record<string, RuleFailure[]>;
};

export type ImageHostFeedback = {
  Status: string;
  SelectedHost: string;
  AllowedHosts: string[];
  Warnings?: ImageHostWarning[];
  Reuploaded: boolean;
  Message: string;
};

export type ImageHostWarning = {
  Host: string;
  Message: string;
};

/** Image category shared by capture, selection, upload, and menu workflows. */
export type ScreenshotPurpose = "preview" | "final" | "menu" | "comparison";

export type ScreenshotSelection = {
  /** Prepared disc identity; omitted only by legacy single-disc callers. */
  DiscID?: string;
  Index: number;
  TimestampSeconds: number;
  Frame: number;
  Source: string;
};

/** Actual image processing. Omitted evidence is unknown, not false. */
export type ScreenshotTonemapping = "tonemapped" | "not_tonemapped";

export type ScreenshotImage = {
  /** Observed renderer outcome; omitted for legacy or imported images. */
  Processing?: ScreenshotProcessing;
  Tonemapping?: ScreenshotTonemapping;
  ContentSHA256?: string;
  /** Prepared disc identity; omitted only for unscoped single-disc artifacts. */
  DiscID?: string;
  /** Safe prepared-disc label used for grouped display. */
  DiscName?: string;
  Index: number;
  TimestampSeconds: number;
  Path: string;
  /** Distinguishes preview, normal final, and disc-menu images. */
  Purpose: ScreenshotPurpose;
  Width: number;
  Height: number;
  SizeBytes: number;
  Host?: string;
  ImgURL?: string;
  RawURL?: string;
  WebURL?: string;
  UploadedAt?: string;
};

/** How the DVD navigation engine found a selected menu screen. */
export type DVDMenuDiscovery = "reachable" | "structural";

/** Stable, redacted diagnostic for incomplete DVD menu coverage. */
export type DVDMenuCaptureWarning = {
  /** Machine-readable warning identifier. */
  Code: string;
  /** User-facing path-free warning text. */
  Message: string;
};

/** Path-free pure-Go engine and FFmpeg dvdvideo capability metadata. */
export type DVDMenuEngineInfo = {
  /** Bundled pure-Go engine implementation version. */
  EngineVersion: string;
  /** Capture metadata contract version. */
  SchemaVersion: number;
  /** Engine stages available in this build. */
  SupportedFeatures: string[];
  /** Bounded first line of FFmpeg version output. */
  FFmpegVersion: string;
  /** Whether FFmpeg exposes the required dvdvideo menu options. */
  FFmpegDVDVideo: boolean;
  /** Required dvdvideo options absent from the capability probe. */
  MissingFFmpegOptions: string[];
};

/** Persisted menu image plus its navigation discovery source. */
export type DVDMenuCaptureImage = ScreenshotImage & {
  /** Whether navigation or structural inventory found the screen. */
  Discovery: DVDMenuDiscovery;
};

/** Final or partial result of one bounded automatic DVD menu capture. */
export type DVDMenuCaptureResult = {
  /** Host filesystem path of the prepared DVD source. */
  SourcePath: string;
  /** Persisted automatic captures in display order. */
  Images: DVDMenuCaptureImage[];
  /** Menu language requested from the engine. */
  SelectedLanguage: string;
  /** DVD region override; zero means none. */
  Region: number;
  /** Number of structurally inventoried menu programs. */
  DiscoveredMenus: number;
  /** Number of distinct VM states evaluated. */
  VisitedStates: number;
  /** Number of authored button commands evaluated. */
  VisitedButtons: number;
  /** Configured upper bound on automatic captures. */
  MaxItems: number;
  /** True when every selected screen was captured without coverage warnings. */
  Complete: boolean;
  /** True when warnings prevented complete navigation or rendering coverage. */
  Partial: boolean;
  /** True when MaxItems excluded eligible screens. */
  Truncated: boolean;
  /** Deduplicated coverage diagnostics. */
  Warnings: DVDMenuCaptureWarning[];
  /** Engine and FFmpeg capability used for capture. */
  Engine: DVDMenuEngineInfo;
};

export type ScreenshotError = {
  Index: number;
  Message: string;
};

export type ScreenshotResult = {
  SourcePath: string;
  Purpose: ScreenshotPurpose;
  Images: ScreenshotImage[];
  Tonemapped: boolean;
  UsedLibplacebo: boolean;
  Errors: ScreenshotError[];
};

export type ScreenshotPlan = {
  SourcePath: string;
  /** Identifies the reviewed plan used to import saved tracker images. */
  SavedImagePlanID?: string;
  AutomaticPackScreenshots?: boolean;
  DiscType: string;
  /** Independent prepared-disc timelines; absent for legacy single-source plans. */
  Discs?: ScreenshotDiscPlan[];
  DurationSeconds: number;
  FrameRate: number;
  SuggestedSelections: ScreenshotSelection[];
  /** Validated tracker image URLs available for explicit selection. */
  SavedTrackerImages?: { TrackerID: string; Host: string; URL: string; PreviewURL?: string }[];
  ExistingScreenshots: ScreenshotImage[];
  ExistingTrackerScreenshots: ScreenshotImage[];
  FinalSelections: ScreenshotImage[];
  TrackerImageLinks: ScreenshotLinkedImage[];
  PreviewImages: ScreenshotImage[];
  MetadataTimestamp: string;
  RequiresManualFrames: boolean;
};

/** One prepared disc timeline and its suggested screenshot selections. */
export type ScreenshotDiscPlan = {
  DiscID: string;
  DiscName: string;
  DurationSeconds: number;
  FrameRate: number;
  SuggestedSelections: ScreenshotSelection[];
};

export type ScreenshotLinkedImage = {
  Tonemapping?: ScreenshotTonemapping;
  ContentSHA256?: string;
  Tracker: string;
  URL: string;
  PreviewURL?: string;
  Path: string;
  Host?: string;
};

export type UploadedImageLink = {
  Tonemapping?: ScreenshotTonemapping;
  ContentSHA256?: string;
  SourcePath: string;
  ImagePath: string;
  Purpose?: "preview" | "final" | "menu" | "audio_analysis" | "hdr_analysis";
  Host: string;
  UsageScope: string;
  ImgURL: string;
  RawURL: string;
  WebURL: string;
  SizeBytes: number;
  UploadedAt: string;
};

export type UploadImageHostFailure = {
  Host: string;
  UsageScope: string;
  Trackers: string[];
  Message: string;
};

/** Advisory terminal and non-terminal states for one image-host attempt. */
export type ImageUploadProgressStatus = "running" | "completed" | "failed";

/** Absolute image-host progress snapshot correlated to one upload command. */
export type ImageUploadProgressUpdate = {
  /** Binds the update to one image-upload command. */
  correlationID: string;
  /** Stable host/scope row identifier within the command. */
  attemptID: string;
  /** Normalized configured image-host name. */
  host: string;
  /** Global or tracker-owned persistence scope. */
  usageScope: string;
  /** Trackers served by this host attempt. */
  trackers: string[];
  /** Whether this attempt follows an earlier host failure. */
  fallback: boolean;
  /** Succeeded, failed, and reused images in terminal states. */
  completed: number;
  /** Selected images required on this host. */
  total: number;
  /** Successful network uploads in this attempt. */
  succeeded: number;
  /** Network uploads that did not produce a usable link. */
  failed: number;
  /** Images satisfied by existing persisted host records. */
  reused: number;
  /** Latest advisory state for this host attempt. */
  status: ImageUploadProgressStatus;
  /** Frontend-safe detail for the latest transition. */
  message: string;
  /** UTC RFC3339 timestamp assigned by the WebUI boundary. */
  timestamp: string;
};

export type UploadImagesResult = {
  Links: UploadedImageLink[];
  Failures: UploadImageHostFailure[];
  /** Every host attempt that failed, including failures recovered by fallback. */
  FailedHosts?: string[];
};

export type HistoryEntry = {
  LogsOnly?: boolean;
  SourcePath: string;
  ReleaseTitle: string;
  ReleaseSource: string;
  ReleaseResolution: string;
  MetadataUpdatedAt: string;
  LatestUploadStatus: string;
  LatestUploadAt: string;
  RuleFailureCount: number;
  /** Number of explicitly advisory rule results; absent on older API responses. */
  RuleAdvisoryCount?: number;
};

export type HistoryUploadRecord = {
  Tracker: string;
  Status: string;
  CreatedAt: string;
  SourcePath: string;
};

export type HistoryTrackerMetadata = {
  SourcePath: string;
  Tracker: string;
  TrackerID: string;
  InfoHash: string;
  TMDBID: number;
  IMDBID: number;
  TVDBID: number;
  MALID: number;
  Category: string;
  Description: string;
  ImageURLs: string[];
  Filename: string;
  Matched: boolean;
  UpdatedAt: string;
};

export type HistoryRuleFailure = {
  SourcePath: string;
  Tracker: string;
  Rule: string;
  Reason: string;
  Disposition?: "advisory" | "waivable" | "strict" | string;
  Authorized: boolean;
  CreatedAt: string;
};

export type HistoryOverview = {
  SourcePath: string;
  ReleaseTitle: string;
  ReleaseSource: string;
  ReleaseResolution: string;
  MetadataUpdatedAt: string;
  LatestUploadStatus: string;
  LatestUploadAt: string;
  StatusLabel: string;
  Metadata: Record<string, unknown>;
  Release: ReleaseRef;
  Identity: ExternalIdentity;
  Display: PreparedReleaseDisplay;
  ReleaseNameOverrides: ReleaseNameOverrides;
  DescriptionOverride: {
    SourcePath: string;
    GroupKey: string;
    Description: string;
    UpdatedAt: string;
  };
  DescriptionOverrides: Array<{
    SourcePath: string;
    GroupKey: string;
    Description: string;
    UpdatedAt: string;
  }>;
  PlaylistSelection: {
    SourcePath: string;
    SelectedPlaylists: string[];
    UseAll: boolean;
    UpdatedAt: string;
  };
  TrackerMetadata: HistoryTrackerMetadata[];
  TrackerRuleFailures: HistoryRuleFailure[];
  Screenshots: Array<{
    SourcePath: string;
    ImagePath: string;
    Purpose: string;
    CapturedAt: string;
  }>;
  FinalSelections: Array<{
    SourcePath: string;
    ImagePath: string;
    Order: number;
    Source: string;
    SelectedAt: string;
  }>;
  UploadedImages: UploadedImageLink[];
  UploadHistory: HistoryUploadRecord[];
};

export type ScreenshotPreviewImage = {
  image: ScreenshotImage;
  dataUri: string;
};

export type TrackerUploadItem = {
  name: string;
  config: ConfigMap;
};

export type ConfigValue = string | number | boolean | null | ConfigMap | ConfigValue[];
export type ConfigMap = { [key: string]: ConfigValue };
export type TrackerCatalogField = {
  key: string;
  yamlKey: string;
  default: ConfigValue;
  activation: boolean;
};
export type TrackerCatalogEntry = {
  name: string;
  family: "unit3d" | "azfamily" | "standalone" | string;
  baseURL: string;
  uploadContentMode: "none" | "screenshots" | "description" | "optional_description";
  fields: TrackerCatalogField[];
  configured: boolean;
  default?: boolean;
};
export type TrackerCatalog = {
  entries: TrackerCatalogEntry[];
  unsupported: string[];
};
export type ImageHostPolicyMetadata = {
  UploadHosts?: string[];
  TrackerUploadHosts?: Record<string, string[]>;
  OwnedHosts?: Record<string, string>;
  UnavailableConnectionTests?: Record<string, string>;
};
export type FieldType = "string" | "number" | "boolean";
export type FieldMeta = {
  key: string;
  label?: string;
  help?: string;
  type?: FieldType;
  inputType?: "password";
  advanced?: boolean;
  sensitive?: boolean;
  commaSeparated?: boolean;
  options?: Array<{ value: string; label: string }>;
};

export type ReleaseNameEditState = {
  category: string;
  type: string;
  source: string;
  resolution: string;
  tag: string;
  service: string;
  edition: string;
  season: string;
  episode: string;
  episodeTitle: string;
  manualYear: string;
  manualDate: string;
  useSeasonEpisode: boolean;
  noSeason: boolean;
  noYear: boolean;
  noAKA: boolean;
  noTag: boolean;
  noEpisodeTitle: boolean;
  noDistributor: boolean;
  noEdition: boolean;
  noDub: boolean;
  noDual: boolean;
  dualAudio: boolean;
  region: string;
};

export type ReleaseNameTouchedState = {
  category: boolean;
  type: boolean;
  source: boolean;
  resolution: boolean;
  tag: boolean;
  service: boolean;
  edition: boolean;
  season: boolean;
  episode: boolean;
  episodeTitle: boolean;
  manualYear: boolean;
  manualDate: boolean;
  useSeasonEpisode: boolean;
  noSeason: boolean;
  noYear: boolean;
  noAKA: boolean;
  noTag: boolean;
  noEpisodeTitle: boolean;
  noDistributor: boolean;
  noEdition: boolean;
  noDub: boolean;
  noDual: boolean;
  dualAudio: boolean;
  region: boolean;
};

export type ReleaseNameIDEditState = {
  tmdb: string;
  imdb: string;
  tvdb: string;
  tvmaze: string;
};

export type DetailItem = {
  label: string;
  value: string;
  mono?: boolean;
  blocks?: DetailBlock[];
};

export type DetailBlock = {
  text?: string;
  imageUrl?: string;
  imageAlt?: string;
};

export type PlaylistItem = {
  file: string;
  size: number;
};

export type PlaylistInfo = {
  id: string;
  discId: string;
  discName: string;
  file: string;
  duration: number;
  items: PlaylistItem[];
  score: number;
  edition: string;
};

export type PlaylistSelection = {
  SourcePath: string;
  SelectedPlaylists: string[];
  UseAll: boolean;
  UpdatedAt: string;
};

/** A selectable or navigable host filesystem path, rather than a browser-local file. */
export type BrowseDirectoryEntry = {
  name: string;
  path: string;
  isDir: boolean;
  /** Filesystem-reported size in bytes; virtual root entries use zero. */
  size: number;
  /** UTC RFC3339 timestamp, or empty for a virtual root entry. */
  modifiedAt: string;
};

/** A directory listing, root listing, or bounded recursive search result. */
export type BrowseDirectoryResponse = {
  /** The returned view; an initial directory request can resolve to roots. */
  scope: "roots" | "directory";
  /** Search hit a time, entry, or result limit, or could not inspect a directory or matching entry. */
  incomplete?: boolean;
  /** Listed host directory; empty for root listings and recursive searches. */
  currentPath: string;
  /** Navigable host parent; empty for roots scope or at an authorized root boundary. */
  parentPath: string;
  mode: "file" | "folder";
  entries: BrowseDirectoryEntry[];
};

/** Selects host directory contents or recursive name matches across authorized roots. */
export type BrowseDirectoryRequest = {
  /** Roots scope lists or searches roots; omission preserves initial-path fallback and root selection. */
  scope?: "roots" | "directory";
  /** Roots-only name query, at most 1024 UTF-8 bytes; normalized-empty queries list roots. */
  query?: string;
  /** Host path or file whose parent is listed; must be empty in roots scope. */
  path: string;
  /** File mode includes recognized video files alongside directories. */
  mode: "file" | "folder";
};
