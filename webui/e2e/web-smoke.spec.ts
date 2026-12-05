// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { createServer } from "node:http";
import { execFile } from "node:child_process";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { promisify } from "node:util";
import { expect, test } from "@playwright/test";
import { createE2EWorkspace, e2eBinary, startApp, type AppServer } from "./helpers/e2eHarness";
import type { ApplicationInfo } from "../src/types";

test("embedded web boots with dev auth, navigates core pages, and reports invalid paths", async ({
  page,
}) => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace);
    const applicationInfoResponse = page.waitForResponse((response) =>
      response.url().endsWith("/api/app/GetApplicationInfo"),
    );
    await page.goto(app.url);
    await expect(page.getByRole("heading", { name: "Build Release Name" })).toBeVisible();

    const applicationInfo = (await (await applicationInfoResponse).json()) as ApplicationInfo;
    const releaseVersion = applicationInfo.version.trim();
    const developmentBuild = ["", "dev", "(devel)"].includes(releaseVersion.toLowerCase());
    const expectedVersion = developmentBuild
      ? `${applicationInfo.buildIdentifier}${applicationInfo.buildTime ? ` (${applicationInfo.buildTime.slice(0, 10)})` : ""}`
      : releaseVersion;
    await expect(page.getByTitle(expectedVersion)).toBeVisible();
    await expect(page.getByRole("link", { name: "Open the autobrr Discord" })).toHaveAttribute(
      "href",
      "https://discord.autobrr.com",
    );
    await expect(page.getByRole("link", { name: "Open autobrr/upbrr on GitHub" })).toHaveAttribute(
      "href",
      "https://github.com/autobrr/upbrr",
    );

    await page.getByRole("button", { name: "Settings" }).click();
    await expect(page.getByRole("heading", { name: "Settings" })).toBeVisible();
    await page.getByRole("button", { name: "Reload" }).click();
    await expect(page.getByText("Configuration", { exact: true })).toBeVisible();

    const dependency = applicationInfo.dependencies.find(
      ({ path }) => path === "github.com/autobrr/go-bdinfo",
    );
    expect(dependency).toBeDefined();
    await page.getByRole("button", { name: "Application Details" }).click();
    const dependencyName = page.getByTitle("github.com/autobrr/go-bdinfo");
    await expect(dependencyName).toHaveText("go-bdinfo");
    await expect(dependencyName.locator("..")).toContainText(dependency?.version ?? "");

    await page.getByRole("button", { name: "Logging" }).click();
    await expect(page.getByRole("heading", { name: "Logging" })).toBeVisible();

    await page.getByRole("button", { name: "History" }).click();
    await expect(page.getByRole("heading", { name: "History" })).toBeVisible();

    await page.getByRole("button", { name: "Input" }).click();
    await page.getByLabel("Source path").fill("Z:\\missing\\e2e.mkv");
    await page.getByRole("button", { name: "Fetch metadata" }).click();
    const error = page.locator(".error");
    await expect(error).toContainText("The source path is unavailable.");
    await expect(error).toContainText("Recovery: edit input.");
    await expect(error).not.toContainText("Z:\\missing\\e2e.mkv");
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test("description defaults preview reflects draft order and survives an embedded app restart", async ({
  page,
}) => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  const outgoing: string[] = [];
  const localOrigins = new Set<string>();
  const unavailable = new Set(["ListDescriptionDefaultsTrackers", "PreviewDescriptionDefaults"]);
  try {
    const cfg = await readFile(workspace.configPath, "utf8");
    await writeFile(
      workspace.configPath,
      cfg +
        "\ndescription_settings:\n  tracker_section_orders:\n    AITHER: [audio_analysis, template]\n",
    );
    app = await startApp(workspace);
    localOrigins.add(new URL(app.url).origin);
    await page.route("**/*", async (route) => {
      if (!localOrigins.has(new URL(route.request().url()).origin)) {
        outgoing.push(route.request().url());
        await route.abort();
        return;
      }
      const endpoint = new URL(route.request().url()).pathname.split("/").at(-1) ?? "";
      if (unavailable.delete(endpoint)) {
        await route.fulfill({ status: 503, json: { error: "Unavailable" } });
        return;
      }
      await route.continue();
    });
    await page.goto(app.url);
    const navigation = page.getByRole("navigation", { name: "Workspace" });
    const openDescriptionSettings = async () => {
      await navigation.getByRole("button", { name: "Settings", exact: true }).click();
      await page
        .getByRole("navigation", { name: "Settings sections" })
        .getByRole("button", { name: "Description", exact: true })
        .click();
    };
    const headings = page.getByRole("region", { name: "Global analysis headings" });
    const audioHeading = headings.getByRole("textbox", { name: "Audio plots heading" });
    const hdrHeading = headings.getByRole("textbox", { name: "HDR plots heading" });
    await openDescriptionSettings();
    await expect(audioHeading).toHaveValue("");
    await expect(hdrHeading).toHaveValue("");
    await audioHeading.fill("Audio tracks");
    await hdrHeading.fill("HDR measurements");
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await expect(page.getByText("Settings saved and applied.", { exact: true })).toBeVisible();
    await navigation.getByRole("button", { name: "Descriptions", exact: true }).click();
    const reload = page.getByRole("button", { name: "Reload", exact: true });
    await expect(page.getByRole("alert")).toContainText(
      "Could not load description preview trackers.",
    );
    await reload.click();
    const tracker = page.getByRole("combobox", { name: "Preview tracker" });
    const sample = page.getByRole("region", { name: "Mock description" });
    await expect(sample.getByRole("alert")).toBeVisible();
    await reload.click();
    await expect(sample.getByText("Sample release notes.", { exact: false })).toBeVisible();
    await tracker.selectOption("AITHER");
    await expect(headings).toHaveCount(0);
    const layout = page.getByRole("region", { name: "Description layout" });
    await expect(layout.getByRole("listitem").nth(0)).toContainText("Audio analysis");
    await expect(layout.getByRole("listitem").nth(1)).toContainText("HDR analysis");
    await expect
      .poll(async () => {
        const text = await sample.innerText();
        const audio = text.indexOf("Audio tracks");
        const hdr = text.indexOf("HDR measurements");
        return audio >= 0 && audio < hdr && hdr < text.indexOf("Sample release notes");
      })
      .toBe(true);
    await layout.getByRole("button", { name: "Reset order", exact: true }).click();
    await expect(sample.getByText("Audio tracks", { exact: true })).toBeVisible();
    const override = page.getByRole("textbox", { name: "Audio analysis heading override" });
    await expect(override).toHaveAttribute("placeholder", "Audio tracks");
    await override.fill("Audio evidence");
    const audio = sample.getByText("Audio evidence", { exact: true });
    const hdr = sample.getByText("HDR measurements", { exact: true });
    await expect(audio).toBeVisible();
    await expect(hdr).toBeVisible();
    const expectHDRFirst = async () => {
      await expect
        .poll(async () => {
          const text = await sample.innerText();
          const hdrPosition = text.indexOf("HDR measurements");
          return hdrPosition >= 0 && hdrPosition < text.indexOf("Audio evidence");
        })
        .toBe(true);
    };
    await page.getByRole("button", { name: "Move HDR analysis up" }).click();
    await expectHDRFirst();
    await page.getByRole("button", { name: "Move Imported or custom text up" }).click();
    await expect
      .poll(async () => {
        const text = await sample.innerText();
        const notes = text.indexOf("Sample release notes");
        return notes >= 0 && notes < text.indexOf("The Lantern Coast");
      })
      .toBe(true);

    const showAnalysis = page.getByRole("checkbox", { name: "Show audio analysis" });
    await showAnalysis.uncheck();
    await expect(sample.getByText("Sample release notes.", { exact: false })).toBeVisible();
    await expect(audio).toHaveCount(0);
    await expect(hdr).toBeVisible();
    await showAnalysis.check();
    await expect(audio).toBeVisible();

    await tracker.selectOption("PTP");
    await expect(sample).toContainText("Matroska");
    await expect(sample.getByText("Audio tracks", { exact: true })).toBeVisible();
    await expect(hdr).toBeVisible();
    await expect(override).toHaveValue("");
    await expect(page.getByRole("button", { name: "Reset order", exact: true })).toBeDisabled();
    const saved = page.waitForResponse((response) =>
      response.url().endsWith("/api/app/SaveConfig"),
    );
    await page.getByRole("button", { name: "Save", exact: true }).click();
    const result = await saved;
    expect(result.ok()).toBe(true);
    const payload = JSON.parse(result.request().postDataJSON().Payload) as {
      Description: {
        AudioPlotsLabel?: string;
        HDRPlotsLabel?: string;
        Labels?: Record<string, string>;
        TrackerSectionOrders?: Record<string, string[]>;
      };
    };
    expect(payload.Description).toMatchObject({
      AudioPlotsLabel: "Audio tracks",
      HDRPlotsLabel: "HDR measurements",
      Labels: { "aither.audio_plots": "Audio evidence" },
    });
    expect(payload.Description.TrackerSectionOrders?.AITHER?.slice(0, 2)).toEqual([
      "kept",
      "template",
    ]);

    await expect(page.getByRole("button", { name: "Save", exact: true })).toBeDisabled();
    await expect(page.getByRole("region", { name: "Description settings controls" })).toContainText(
      /saved|active/i,
    );
    expect(workspace.fake.counters.trackerUploads).toBe(0);
    expect(workspace.fake.counters.imageUploads).toBe(0);
    expect(outgoing).toEqual([]);

    await page.reload();
    await tracker.selectOption("AITHER");
    await expect(override).toHaveValue("Audio evidence");
    await app.stop();
    app = await startApp(workspace, { seed: false });
    // A pending event-stream reconnect may still target the stopped local app.
    localOrigins.add(new URL(app.url).origin);
    await page.goto(new URL("description-defaults", app.url).toString());
    await tracker.selectOption("AITHER");
    await expect(override).toHaveValue("Audio evidence");
    await expectHDRFirst();
    await expect
      .poll(async () => {
        const text = await sample.innerText();
        const notes = text.indexOf("Sample release notes");
        return notes >= 0 && notes < text.indexOf("The Lantern Coast");
      })
      .toBe(true);
    await override.clear();
    await expect(sample.getByText("Audio tracks", { exact: true })).toBeVisible();
    await openDescriptionSettings();
    await expect(audioHeading).toHaveValue("Audio tracks");
    await expect(hdrHeading).toHaveValue("HDR measurements");
    expect(outgoing).toEqual([]);
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test("authenticated appearance is applied before login paint and stays in sync across tabs", async ({
  page,
  context,
}) => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace, { devNoAuth: false });
    await page.addInitScript(() => {
      if (!sessionStorage.getItem("appearance-e2e-seeded")) {
        localStorage.setItem(
          "upbrr:appearance:v1",
          JSON.stringify({ version: 1, theme: "kanagawa-wave", mode: "dark", accents: {} }),
        );
        sessionStorage.setItem("appearance-e2e-seeded", "1");
      }
      const observer = new MutationObserver(() => {
        if (!document.body) return;
        (window as Window & { __themeAtBody?: string }).__themeAtBody =
          document.documentElement.dataset.theme;
        observer.disconnect();
      });
      observer.observe(document, { childList: true, subtree: true });
    });

    await page.goto(app.url);
    await expect(page.getByRole("heading", { name: "Sign In" })).toBeVisible();
    expect(
      await page.evaluate(() => (window as Window & { __themeAtBody?: string }).__themeAtBody),
    ).toBe("kanagawa-wave");
    expect(await page.locator("html").getAttribute("class")).toContain("dark");
    await page.getByLabel("Username").fill("e2e-user");
    await page.getByLabel("Password").fill("synthetic-e2e-password");
    await page.getByRole("button", { name: "Sign In" }).click();
    await expect(page.getByRole("heading", { name: "Set Browse Access" })).toBeVisible();
    await page.getByLabel("Browse root").fill(workspace.root);
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(page.getByRole("heading", { name: "Build Release Name" })).toBeVisible();
    expect(await page.locator("html").getAttribute("data-theme")).toBe("kanagawa-wave");

    await page.getByRole("button", { name: "Appearance" }).click();
    await expect(page.getByRole("heading", { name: "Appearance" })).toBeVisible();
    await page.setViewportSize({ width: 390, height: 844 });
    for (const mode of ["Dark", "Light"] as const) {
      await page.getByRole("radio", { name: mode }).click();
      for (const [name, id] of [
        ["Minimal", "minimal"],
        ["autobrr", "autobrr"],
        ["Kanagawa Dragon", "kanagawa-dragon"],
        ["Kanagawa Wave", "kanagawa-wave"],
        ["The Kyle", "the-kyle"],
        ["Napster", "napster"],
        ["Nightwalker", "nightwalker"],
        ["Swizzin", "swizzin"],
      ] as const) {
        await page.getByRole("radio", { name }).locator("..").click();
        await expect(page.locator("html")).toHaveAttribute("data-theme", id);
        const layout = await page.evaluate(() => ({
          colorScheme: getComputedStyle(document.documentElement).colorScheme,
          scrollWidth: document.documentElement.scrollWidth,
          viewportWidth: innerWidth,
        }));
        expect(layout.colorScheme, `${name} ${mode} color scheme`).toBe(
          id === "napster" ? "light" : mode.toLowerCase(),
        );
        expect(layout.scrollWidth, `${name} ${mode} mobile overflow`).toBeLessThanOrEqual(
          layout.viewportWidth,
        );
        const contrast = await page.evaluate(() => {
          const style = getComputedStyle(document.documentElement);
          const canvas = document.createElement("canvas");
          canvas.width = canvas.height = 1;
          const context = canvas.getContext("2d", { willReadFrequently: true });
          if (!context) throw new Error("Canvas color sampling is unavailable");
          const luminance = (token: string) => {
            context.clearRect(0, 0, 1, 1);
            context.fillStyle = style.getPropertyValue(token).trim();
            context.fillRect(0, 0, 1, 1);
            const channels = context.getImageData(0, 0, 1, 1).data;
            const linear = [channels[0], channels[1], channels[2]].map((channel) => {
              const value = channel / 255;
              return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4;
            });
            return linear[0] * 0.2126 + linear[1] * 0.7152 + linear[2] * 0.0722;
          };
          const ratio = (foreground: string, background: string) => {
            const values = [luminance(foreground), luminance(background)].sort((a, b) => b - a);
            return (values[0] + 0.05) / (values[1] + 0.05);
          };
          return {
            body: ratio("--foreground", "--background"),
            card: ratio("--card-foreground", "--card"),
            button: ratio("--primary-foreground", "--primary"),
            sidebar: ratio("--sidebar-foreground", "--sidebar"),
          };
        });
        for (const [surface, ratio] of Object.entries(contrast)) {
          expect.soft(ratio, `${name} ${mode} ${surface} contrast`).toBeGreaterThanOrEqual(4.5);
        }
      }
      for (const theme of ["Kanagawa Dragon", "Kanagawa Wave"] as const) {
        await page.getByRole("radio", { name: theme }).locator("..").click();
        for (const accent of ["blueish", "pink", "green", "purple", "grayish", "orange"]) {
          await page.getByRole("button", { name: accent, exact: true }).click();
          await expect(page.locator("html")).toHaveAttribute("data-accent", accent);
          const contrast = await page.evaluate(() => {
            const style = getComputedStyle(document.documentElement);
            const canvas = document.createElement("canvas");
            canvas.width = canvas.height = 1;
            const context = canvas.getContext("2d", { willReadFrequently: true });
            if (!context) throw new Error("Canvas color sampling is unavailable");
            const luminance = (token: string) => {
              context.clearRect(0, 0, 1, 1);
              context.fillStyle = style.getPropertyValue(token).trim();
              context.fillRect(0, 0, 1, 1);
              const channels = context.getImageData(0, 0, 1, 1).data;
              const linear = [channels[0], channels[1], channels[2]].map((channel) => {
                const value = channel / 255;
                return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4;
              });
              return linear[0] * 0.2126 + linear[1] * 0.7152 + linear[2] * 0.0722;
            };
            const values = [luminance("--primary"), luminance("--primary-foreground")].sort(
              (a, b) => b - a,
            );
            return (values[0] + 0.05) / (values[1] + 0.05);
          });
          expect.soft(contrast, `${theme} ${mode} ${accent} contrast`).toBeGreaterThanOrEqual(4.5);
        }
      }
    }
    await page.getByRole("radio", { name: "Minimal" }).locator("..").click();
    await page.getByRole("radio", { name: "Light" }).click();
    await expect(page.locator("html")).toHaveClass(/light/);
    await page.getByRole("radio", { name: "Dark" }).click();
    await expect(page.locator("html")).toHaveClass(/dark/);
    await page.getByRole("radio", { name: "Napster" }).locator("..").click();
    await expect(page.locator("html")).toHaveClass(/light/);
    await page.getByRole("radio", { name: "Swizzin" }).locator("..").click();
    await expect(page.locator("html")).toHaveClass(/dark/);
    await page.getByRole("radio", { name: "Napster" }).focus();
    await page.keyboard.press("ArrowRight");
    await expect(page.getByRole("radio", { name: "Nightwalker" })).toBeChecked();
    await expect(page.locator("html")).toHaveAttribute("data-theme", "nightwalker");
    await page.getByRole("radio", { name: "Swizzin" }).locator("..").click();
    await page.reload();
    await expect(page.locator("html")).toHaveAttribute("data-theme", "swizzin");

    const other = await context.newPage();
    await other.goto(app.url);
    await other.getByRole("button", { name: "Appearance" }).click();
    await other.getByRole("radio", { name: "Minimal" }).locator("..").click();
    await expect(page.locator("html")).toHaveAttribute("data-theme", "minimal");
    await other.close();
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test("dirty settings survive navigation and require confirmation before logout or reload", async ({
  page,
}) => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace, { devNoAuth: false });
    await page.goto(app.url);
    await page.getByLabel("Username").fill("e2e-user");
    await page.getByLabel("Password").fill("synthetic-e2e-password");
    await page.getByRole("button", { name: "Sign In" }).click();
    await page.getByRole("heading", { name: "Set Browse Access" }).waitFor();
    await page.getByLabel("Browse root").fill(workspace.root);
    await page.getByRole("button", { name: "Continue" }).click();
    await page.getByRole("heading", { name: "Build Release Name" }).waitFor();

    await page.getByRole("button", { name: "Logging" }).click();
    const runtimeLevel = page.getByRole("combobox", { name: "Runtime log level" });
    await expect(runtimeLevel).toHaveAccessibleDescription(/after Save/);
    const updatedLevel = (await runtimeLevel.inputValue()) === "debug" ? "trace" : "debug";
    const save = page.getByRole("button", { name: "Save", exact: true });
    await runtimeLevel.selectOption(updatedLevel);
    await save.click();
    await expect(page.getByText("Settings saved and applied.")).toBeVisible();
    await expect(save).toBeDisabled();
    await page.getByRole("button", { name: "Reload" }).click();
    await expect(runtimeLevel).toHaveValue(updatedLevel);
    const budget = page.getByRole("spinbutton", { name: "Total log-file budget (MB)" });
    await expect(budget).toHaveValue("50");
    await budget.fill("51");
    await expect(page.getByRole("button", { name: "Save", exact: true })).toBeEnabled();
    await page.getByRole("button", { name: "History" }).click();
    await page.goBack();
    await expect(budget).toHaveValue("51");

    page.once("dialog", async (dialog) => {
      expect(dialog.type()).toBe("confirm");
      expect(dialog.message()).toContain("Discard unsaved settings and reload");
      await dialog.dismiss();
    });
    await page.getByRole("button", { name: "Reload" }).click();
    await expect(budget).toHaveValue("51");

    page.once("dialog", async (dialog) => {
      expect(dialog.type()).toBe("confirm");
      expect(dialog.message()).toContain("Discard unsaved settings");
      await dialog.dismiss();
    });
    await page.getByRole("button", { name: "Logout" }).click();
    await expect(budget).toHaveValue("51");

    page.once("dialog", async (dialog) => {
      expect(dialog.type()).toBe("beforeunload");
      await dialog.dismiss();
    });
    await page.evaluate(() => window.location.reload());
    await expect(budget).toHaveValue("51");

    page.once("dialog", async (dialog) => {
      expect(dialog.type()).toBe("confirm");
      await dialog.accept();
    });
    await page.getByRole("button", { name: "Logout" }).click();
    await expect(page.getByRole("heading", { name: "Sign In" })).toBeVisible();
    await expect(page.getByLabel("Password")).toHaveValue("");
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test("session loss in another tab discards private drafts and cached data", async ({
  page,
  context,
}) => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace, { devNoAuth: false });
    await page.goto(app.url);
    await page.getByLabel("Username").fill("e2e-user");
    await page.getByLabel("Password").fill("synthetic-e2e-password");
    await page.getByRole("button", { name: "Sign In" }).click();
    await page.getByRole("heading", { name: "Set Browse Access" }).waitFor();
    await page.getByLabel("Browse root").fill(workspace.root);
    await page.getByRole("button", { name: "Continue" }).click();
    await page.getByRole("heading", { name: "Build Release Name" }).waitFor();

    await page.getByRole("button", { name: "Logging" }).click();
    const budget = page.getByRole("spinbutton", { name: "Total log-file budget (MB)" });
    await expect(budget).toHaveValue("50");
    await budget.fill("51");
    await expect(page.getByRole("button", { name: "Save", exact: true })).toBeEnabled();

    const other = await context.newPage();
    await other.goto(app.url);
    await other.getByRole("button", { name: "Logout" }).click();
    await expect(other.getByRole("heading", { name: "Sign In" })).toBeVisible();
    await other.close();

    await page.getByRole("button", { name: "History" }).click();
    await expect(page.getByRole("heading", { name: "Sign In" })).toBeVisible();
    await expect(
      page.getByText("Your session ended. Sign in again; unsaved settings were discarded."),
    ).toBeVisible();
    await expect(page.getByLabel("Password")).toHaveValue("");

    await page.getByLabel("Password").fill("synthetic-e2e-password");
    await page.getByRole("button", { name: "Sign In" }).click();
    await page.getByRole("heading", { name: "History" }).waitFor();
    await page.getByRole("button", { name: "Logging" }).click();
    await expect(budget).toHaveValue("50");
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test("embedded settings generates and revokes a persistent API token", async ({ page }) => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace);
    await page.goto(app.url);
    await page.getByRole("button", { name: "Settings" }).click();
    await page.getByRole("button", { name: "API Tokens" }).click();
    await expect(page.getByRole("heading", { name: "Generate API token" })).toBeVisible();

    await page.getByLabel("Name", { exact: true }).fill("WebUI automation");
    await page.getByLabel("Owner", { exact: true }).fill("webui-owner");
    await page.getByRole("button", { name: "Generate token" }).click();
    const generatedInput = page.getByLabel("Generated API token");
    await expect(generatedInput).toBeVisible();
    const apiToken = await generatedInput.inputValue();
    expect(apiToken.length > 24).toBe(true);

    const authorized = await page.request.post(
      new URL("api/v1/continuations", app.url).toString(),
      {
        headers: {
          Authorization: `Bearer ${apiToken}`,
          "Content-Type": "application/json",
          "Idempotency-Key": "webui-created-token",
        },
        data: {
          goal: "prepared",
          intent: { factInstructions: {} },
        },
      },
    );
    expect(authorized.status()).toBe(400);
    await expect(authorized.json()).resolves.toMatchObject({
      failure: { Code: "invalid_source" },
    });

    await page.getByRole("button", { name: /^Revoke WebUI automation \(.+\)$/ }).click();
    await page.getByRole("button", { name: "Revoke token" }).click();
    await expect(page.getByText("Revoked", { exact: true })).toBeVisible();

    const revoked = await page.request.post(new URL("api/v1/continuations", app.url).toString(), {
      headers: {
        Authorization: `Bearer ${apiToken}`,
        "Content-Type": "application/json",
        "Idempotency-Key": "webui-revoked-token",
      },
      data: {
        goal: "prepared",
        intent: { factInstructions: {} },
      },
    });
    expect(revoked.status()).toBe(401);
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test("embedded tracker settings use the catalog for entries, reset, and unsupported config", async ({
  page,
}) => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace);
    await page.goto(app.url);
    await page.getByRole("button", { name: "Settings" }).click();
    await page.getByRole("button", { name: "Trackers", exact: true }).click();

    await expect(
      page.getByText("BTN", { exact: true }).filter({ visible: true }).first(),
    ).toBeVisible();
    await expect(page.getByText("Unsupported tracker entries")).toBeVisible();
    await expect(page.getByText("OLD", { exact: true })).toBeVisible();

    const save = page.getByRole("button", { name: "Save", exact: true });
    const expectSaveFeedback = async (width: number) => {
      await page.setViewportSize({ width, height: 844 });
      const rejectedMessage = "The settings could not be saved.";
      await page.route(
        "**/api/app/SaveConfig",
        (route) => route.fulfill({ status: 400, json: { error: rejectedMessage } }),
        { times: 1 },
      );
      await save.click();
      const error = page.getByRole("alert").filter({ hasText: rejectedMessage });
      await expect(error).toBeInViewport();
      await expect(save).toBeEnabled();

      await save.click();
      await expect(error).toHaveCount(0);
      await expect(
        page.getByRole("status").filter({ hasText: "Settings saved and applied." }),
      ).toBeInViewport();
    };

    const entryControls = page.locator(".settings-map__header .settings-map__controls");
    const trackerSelector = entryControls.locator("select");
    await expect(trackerSelector.locator('option[value="OLD"]')).toHaveCount(0);
    await trackerSelector.selectOption("BLU");
    await entryControls.getByRole("button", { name: "Add entry" }).click();

    let bluCard = page
      .locator("details.settings-card")
      .filter({ has: page.locator("summary", { hasText: "BLU" }) });
    await expect(bluCard).toBeVisible();
    for (const label of [
      "API key",
      "Anonymous upload",
      "Preferred image host for this tracker",
      "Same-group duplicate-check groups",
      "Personal release groups",
      "Internal release groups",
    ]) {
      await expect(bluCard.getByLabel(label, { exact: true })).toBeVisible();
    }
    await bluCard.getByLabel("API key", { exact: true }).fill("e2e-blu-activation");
    await page.getByLabel("Show advanced", { exact: true }).check();
    const injectionDelay = bluCard.getByLabel("Client injection delay (seconds)", { exact: true });
    await expect(injectionDelay).toHaveValue("");
    await injectionDelay.fill("0.5");

    await expectSaveFeedback(1280);
    await page.getByRole("button", { name: "Reload", exact: true }).click();

    bluCard = page
      .locator("details.settings-card")
      .filter({ has: page.locator("summary", { hasText: "BLU" }) });
    await expect(bluCard).toBeVisible();
    await expect(injectionDelay).toHaveValue("0.5");
    for (const value of ["0", ""]) {
      await injectionDelay.fill(value);
      await save.click();
      await expect(
        page.getByRole("status").filter({ hasText: "Settings saved and applied." }),
      ).toBeVisible();
      await page.getByRole("button", { name: "Reload", exact: true }).click();
      await expect(injectionDelay).toHaveValue(value);
    }
    await bluCard.getByRole("button", { name: "Remove" }).click();
    await expect(bluCard).toHaveCount(0);
    await expect(trackerSelector.locator('option[value="BLU"]')).toHaveCount(1);

    await expectSaveFeedback(390);
    await page.getByRole("button", { name: "Reload", exact: true }).click();
    await expect(
      page.locator("details.settings-card").filter({
        has: page.locator("summary", { hasText: "BLU" }),
      }),
    ).toHaveCount(0);

    const unsupportedCard = page
      .locator(".settings-card")
      .filter({ has: page.locator(".settings-card__summary-name", { hasText: "OLD" }) });
    await unsupportedCard.getByRole("button", { name: "Delete" }).click();
    await expect(page.getByText("OLD", { exact: true })).toHaveCount(0);
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test("embedded TorrentLeech settings expose login and session authentication", async ({ page }) => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace);
    await page.goto(new URL("settings", app.url).toString());
    await page.getByRole("button", { name: "Trackers", exact: true }).click();
    const entryControls = page.locator(".settings-map__header .settings-map__controls");
    await entryControls.getByRole("combobox").selectOption("TL");
    await entryControls.getByRole("button", { name: "Add entry" }).click();

    const tracker = page.locator("details.settings-card").filter({
      has: page.getByText("TL", { exact: true }),
    });
    const password = tracker.getByLabel("Account password", { exact: true });
    const setupURI = tracker.getByLabel("Authenticator setup URI", { exact: true });
    await expect(password).toHaveAttribute("type", "password");
    await expect(setupURI).toHaveAttribute("type", "password");
    await tracker.getByLabel("Account username", { exact: true }).fill("fixture-user");
    await tracker.getByLabel("Account passkey", { exact: true }).fill("fixture-passkey");
    await password.fill("fixture-password");
    await setupURI.fill("otpauth://totp/fixture?secret=JBSWY3DPEHPK3PXP");
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await expect(page.getByText("Settings saved and applied.")).toBeVisible();
    await page.getByRole("button", { name: "Reload", exact: true }).click();
    await expect(password).toHaveValue("[REDACTED]");
    await expect(setupURI).toHaveValue("[REDACTED]");

    await page.getByRole("button", { name: "Tracker authentication", exact: true }).click();
    const auth = page.locator(".tracker-auth-card").filter({
      has: page.getByRole("heading", { name: "TL", exact: true }),
    });
    await expect(auth.getByRole("button", { name: "Check Auth — TL" })).toBeEnabled();
    await expect(auth.getByRole("button", { name: "Import Cookies — TL" })).toBeEnabled();
    await expect(auth.getByText("auto relogin", { exact: true })).toBeVisible();
    await expect(auth.getByText("TOTP", { exact: true })).toBeVisible();
    await expect(auth.getByText("manual 2FA", { exact: true })).toBeVisible();
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

for (const rootCount of [1, 2]) {
  test(`host browser searches ${rootCount} allowed roots and selects exact nested paths`, async ({
    page,
  }) => {
    const workspace = await createE2EWorkspace();
    const allowedRoots = [
      path.join(workspace.root, "first"),
      path.join(workspace.root, "second"),
    ].slice(0, rootCount);
    const forbiddenRoot = path.join(workspace.root, "forbidden");
    const fileName = "Beacon_Voyage.mkv";
    const folderName = "Beacon-Voyage";
    let app: AppServer | undefined;
    try {
      for (const root of [...allowedRoots, forbiddenRoot]) {
        await mkdir(path.join(root, "nested", folderName), { recursive: true });
        await writeFile(path.join(root, "nested", fileName), "synthetic media fixture");
        await writeFile(path.join(root, "nested", "Beacon.Voyage.txt"), "not a video");
      }
      // Enough live matches to exercise Tab navigation with a scrollable popup.
      for (let index = 1; index <= 5; index++) {
        await mkdir(path.join(allowedRoots[0], "nested", `${folderName}-${index}`));
      }
      app = await startApp(workspace, { devNoAuth: false });
      await app.stop();
      app = undefined;
      await promisify(execFile)(
        e2eBinary,
        ["auth", "browse-roots", "--config", workspace.configPath, ...allowedRoots],
        { env: workspace.env, windowsHide: true },
      );
      app = await startApp(workspace, { seed: false, devNoAuth: false });
      await page.goto(app.url);
      await page.getByLabel("Username").fill("e2e-user");
      await page.getByLabel("Password").fill("synthetic-e2e-password");
      await page.getByRole("button", { name: "Sign In" }).click();

      const sourceInput = page.getByRole("combobox", { name: "Source path" });
      const browseFile = page.getByRole("button", { name: "Browse file" });
      const selectedRoot = allowedRoots[rootCount - 1];
      const selectedFile = path.join(selectedRoot, "nested", fileName);
      await sourceInput.fill("voyage beacon");
      const sourceMatches = page.getByRole("listbox", { name: "Matching source paths" });
      for (const root of allowedRoots) {
        await expect(
          sourceMatches.getByText(path.join(root, "nested", fileName), { exact: true }),
        ).toBeVisible();
        await expect(
          sourceMatches.getByText(path.join(root, "nested", folderName), { exact: true }),
        ).toBeVisible();
      }
      await expect(sourceMatches.getByText("Beacon.Voyage.txt", { exact: true })).toHaveCount(0);
      await expect(
        sourceMatches.getByText(path.join(forbiddenRoot, "nested", fileName), { exact: true }),
      ).toHaveCount(0);
      await expect(sourceMatches.getByRole("option")).toHaveCount(rootCount * 2 + 5);

      await sourceInput.press("ArrowDown");
      const activeOption = sourceMatches.getByRole("option", { selected: true });
      await expect(activeOption).toHaveCount(1);
      await expect(activeOption).not.toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
      await sourceInput.press("Escape");
      await expect(sourceMatches).toHaveCount(0);
      await expect(sourceInput).toBeFocused();
      await sourceInput.click();
      await sourceInput.press("Tab");
      await expect(browseFile).toBeFocused();
      await expect(sourceMatches).toHaveCount(0);

      await sourceInput.click();
      await sourceMatches.getByText(selectedFile, { exact: true }).click();
      await expect(sourceInput).toHaveValue(selectedFile);
      await expect(sourceMatches).toHaveCount(0);

      await sourceInput.fill("voyage beacon");
      await browseFile.click();
      const dialog = page.getByRole("dialog", { name: "Host browser" });
      const rootSearch = dialog.getByLabel("Search all browse roots");
      await expect(dialog.getByRole("button", { name: /^Open / })).toHaveCount(rootCount);
      await rootSearch.fill("voyage beacon");
      for (const root of allowedRoots) {
        await expect(
          dialog.getByText(path.join(root, "nested", fileName), { exact: true }),
        ).toBeVisible();
      }
      await expect(dialog.getByRole("button", { name: /^Select / })).toHaveCount(rootCount);
      await expect(dialog.getByText("Beacon.Voyage.txt", { exact: true })).toHaveCount(0);
      await expect(
        dialog.getByText(path.join(forbiddenRoot, "nested", fileName), { exact: true }),
      ).toHaveCount(0);

      await dialog.getByRole("button", { name: "Clear search" }).click();
      await expect(rootSearch).toHaveValue("");
      await expect(dialog.getByRole("button", { name: /^Open / })).toHaveCount(rootCount);
      await rootSearch.fill("BEACON Voyage");
      await dialog.getByRole("button", { name: `Select ${selectedFile}`, exact: true }).click();
      await expect(sourceInput).toHaveValue(selectedFile);
      await expect(dialog).toHaveCount(0);

      await page.getByRole("button", { name: "Browse folder" }).click();
      await expect(dialog.getByLabel("Filter this directory")).toBeEnabled();
      await dialog.getByRole("button", { name: "Roots", exact: true }).click();
      await rootSearch.fill("becnvyge");
      const selectedFolder = path.join(selectedRoot, "nested", folderName);
      await expect(
        dialog.getByRole("button", { name: `Select ${selectedFolder}`, exact: true }),
      ).toBeVisible();
      await dialog.getByRole("button", { name: `Open ${selectedFolder}`, exact: true }).click();
      await expect(dialog.getByLabel("Filter this directory")).toHaveValue("");
      await expect(dialog.getByText(selectedFolder, { exact: true })).toBeVisible();
      await dialog.getByRole("button", { name: "Up", exact: true }).click();
      await dialog.getByLabel("Filter this directory").fill("voyage beacon");
      await expect(
        dialog.getByRole("button", { name: `Open ${folderName}`, exact: true }),
      ).toBeVisible();
      await dialog.getByRole("button", { name: `Select ${folderName}`, exact: true }).click();
      await expect(sourceInput).toHaveValue(selectedFolder);
    } finally {
      await app?.stop();
      await workspace.cleanup();
    }
  });
}

test("embedded settings omit retired controls and keep path mapping pairs together", async ({
  page,
}) => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    const config = await readFile(workspace.configPath, "utf8");
    await writeFile(
      workspace.configPath,
      config.replace(
        "torrent_clients: {}",
        `torrent_clients:
  layout:
    type: qbit
    qbit_url: "http://127.0.0.1"
    linked_folder: ["/synthetic/links"]
    automatic_management_paths: ["/synthetic/automatic"]
    local_path: ["/synthetic/local"]
    remote_path: ["/synthetic/client"]`,
      ),
    );
    app = await startApp(workspace);
    await page.setViewportSize({ width: 1440, height: 1000 });
    await page.goto(new URL("settings", app.url).toString());
    await page.getByRole("button", { name: "Metadata", exact: true }).click();
    await page.getByLabel("Show advanced", { exact: true }).check();
    await expect(
      page.getByRole("switch", { name: "Limit tracker lookup to only metadata ids", exact: true }),
    ).toBeVisible();
    await expect(page.getByLabel(/Legacy BTN API key|^BTNAPI$/)).toHaveCount(0);
    await page.getByRole("button", { name: "Screenshot capture", exact: true }).click();
    const vulkan = page.getByRole("button", {
      name: "Help for Use Vulkan/libplacebo tone mapping",
      exact: true,
    });
    await vulkan.hover();
    await expect(page.getByTestId("field-help-content")).toContainText("Dolby Vision Profile 5");
    await expect(page.getByTestId("field-help-content")).toContainText("green/purple");
    await vulkan.press("Escape");
    await page.getByRole("button", { name: "Description", exact: true }).click();
    await page.getByLabel("Show advanced", { exact: true }).check();
    await expect(
      page.getByRole("heading", { name: "Limits and processing", exact: true }),
    ).toHaveCount(0);
    await expect(page.getByLabel(/Pack screenshot count|Pack thumbnail width/)).toHaveCount(0);
    const covers = page.getByRole("button", {
      name: "Help for Disc cover width (pixels)",
      exact: true,
    });
    await covers.hover();
    await expect(page.getByTestId("field-help-content")).toContainText("smaller width");
    await covers.press("Escape");
    await page.getByRole("button", { name: "Sonarr and Radarr", exact: true }).click();
    await page.getByLabel("Show advanced", { exact: true }).check();
    await expect(page.getByRole("heading", { name: "Media paths", exact: true })).toHaveCount(0);
    await page.getByRole("button", { name: "Torrent Clients", exact: true }).click();
    const card = page.getByRole("group", { name: "layout", exact: true });
    await expect(card).toBeVisible();
    const bounds = await Promise.all(
      [
        "Link staging folders 1",
        "Automatic-management source roots 1",
        "Local path mapping roots 1",
        "Client path mapping roots 1",
      ].map((label) => card.getByRole("textbox", { name: label, exact: true }).boundingBox()),
    );
    const [linked, automatic, local, client] = bounds;
    expect(linked && automatic && local && client).toBeTruthy();
    expect(Math.abs(linked!.x - automatic!.x)).toBeLessThan(1);
    expect(automatic!.y).toBeGreaterThan(linked!.y);
    expect(Math.abs(local!.x - client!.x)).toBeLessThan(1);
    expect(client!.y).toBeGreaterThan(local!.y);
    expect(local!.x).toBeGreaterThan(linked!.x);
    for (const label of ["Local path mapping roots", "Client path mapping roots"]) {
      const help = card.getByRole("button", { name: `Help for ${label}`, exact: true });
      await help.hover();
      await expect(page.getByTestId("field-help-content")).toContainText("Docker setups");
      await help.press("Escape");
    }
    for (const width of [1280, 1024, 768, 390]) {
      await page.setViewportSize({ width, height: 844 });
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth),
      ).toBe(true);
    }
    await expect(page.getByRole("button", { name: "Save", exact: true })).toBeDisabled();
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test("embedded settings save ordered TMDB logo language codes", async ({ page }) => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace);
    await page.goto(new URL("settings", app.url).toString());
    await page.getByRole("button", { name: "Description", exact: true }).click();
    await page.getByLabel("Show advanced", { exact: true }).check();
    const picker = page.getByRole("button", { name: "Preferred logo languages", exact: true });
    await picker.click();
    const search = page.getByRole("searchbox", { name: "Search Preferred logo languages" });
    await search.fill("Brazil");
    await page.getByRole("checkbox", { name: /Brazilian Portuguese/ }).check();
    await search.fill("Japanese");
    await page.getByRole("checkbox", { name: /Japanese/ }).check();
    await search.press("Escape");
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await expect(
      page.getByRole("status").filter({ hasText: "Settings saved and applied." }),
    ).toBeVisible();
    const response = await page.request.get(new URL("api/app/GetConfig", app.url).toString());
    expect(response.ok()).toBe(true);
    expect(JSON.parse(await response.json()).Description.LogoLanguage).toBe("pt,ja");
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test.describe("Settings help", () => {
  test.use({ hasTouch: true });

  test("supports touch, focus and dismissal without changing settings on narrow screens", async ({
    page,
  }) => {
    const workspace = await createE2EWorkspace();
    let app: AppServer | undefined;
    try {
      app = await startApp(workspace);
      await page.setViewportSize({ width: 360, height: 780 });
      await page.goto(new URL("settings", app.url).toString());
      const control = page.getByRole("switch", { name: "Show tracker icons", exact: true });
      const checked = await control.isChecked();
      const help = page.getByRole("button", { name: "Help for Show tracker icons", exact: true });
      const save = page.getByRole("button", { name: "Save", exact: true });
      await expect(save).toBeDisabled();
      await help.scrollIntoViewIfNeeded();
      const touchAnchor = await help.boundingBox();
      const controlAnchor = await control.boundingBox();
      const formHeight = await page
        .getByTestId("settings-page")
        .evaluate((element) => element.scrollHeight);
      await help.tap();
      const openedTouchAnchor = await help.boundingBox();
      expect(openedTouchAnchor!.x).toBeCloseTo(touchAnchor!.x, 1);
      expect(openedTouchAnchor!.y).toBeCloseTo(touchAnchor!.y, 1);
      await expect(help).toHaveAttribute("aria-expanded", "true");
      const text = page.getByTestId("field-help-content");
      await expect(text).toBeVisible();
      const box = await text.boundingBox();
      expect(box).not.toBeNull();
      expect(box!.x).toBeGreaterThanOrEqual(0);
      expect(box!.x + box!.width).toBeLessThanOrEqual(360);
      expect(box!.width).toBeLessThanOrEqual(320);
      expect(await control.boundingBox()).toEqual(controlAnchor);
      expect(
        await page.getByTestId("settings-page").evaluate((element) => element.scrollHeight),
      ).toBe(formHeight);
      // Floating content occupies a different vertical band from its trigger.
      expect(
        box!.y + box!.height <= touchAnchor!.y || box!.y >= touchAnchor!.y + touchAnchor!.height,
      ).toBe(true);
      await help.tap();
      await expect(text).toBeHidden();
      await help.tap();
      await expect(text).toBeVisible();
      await page.getByRole("heading", { name: "Settings", exact: true }).tap();
      await expect(text).toBeHidden();
      await help.tap();
      await expect(text).toBeVisible();
      await expect(control).toBeChecked({ checked });
      await expect(save).toBeDisabled();
      await help.press("Escape");
      await expect(text).toBeHidden();
      await control.focus();
      await help.focus();
      await expect(text).toBeVisible();
      await help.press("Escape");
      await expect(text).toBeHidden();
      await page.setViewportSize({ width: 1280, height: 900 });
      await control.focus();
      await help.scrollIntoViewIfNeeded();
      const hoverAnchor = await help.boundingBox();
      // Hovering the label/row must not open optional help.
      await page
        .locator("label[for]")
        .filter({ hasText: /^Show tracker icons$/ })
        .hover();
      await expect(text).toBeHidden();
      await help.hover();
      await expect(text).toBeVisible();
      const openedHoverAnchor = await help.boundingBox();
      expect(openedHoverAnchor!.x).toBeCloseTo(hoverAnchor!.x, 1);
      expect(openedHoverAnchor!.y).toBeCloseTo(hoverAnchor!.y, 1);
      await text.hover();
      await expect(text).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(text).toBeHidden();
      await page.getByRole("heading", { name: "Settings", exact: true }).hover();
      await help.hover();
      await expect(text).toBeVisible();
      const heading = await page
        .getByRole("heading", { name: "Settings", exact: true })
        .boundingBox();
      await page.mouse.move(heading!.x + heading!.width / 2, heading!.y + heading!.height / 2, {
        steps: 10,
      });
      await expect(text).toBeHidden();
      await expect(save).toBeDisabled();
    } finally {
      await app?.stop();
      await workspace.cleanup();
    }
  });
});

test("embedded connection tests use unsaved instance values without saving or uploading", async ({
  page,
}) => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  const requests: string[] = [];
  const provider = createServer((request, response) => {
    requests.push(`${request.method} ${request.url}`);
    expect(request.method).toBe("GET");
    expect(request.url).toBe("/draft/api/v3/system/status");
    response.setHeader("Content-Type", "application/json");
    if (request.headers["x-api-key"] === "synthetic-draft-key") {
      response.end(JSON.stringify({ appName: "Sonarr", version: "4.0.0" }));
    } else {
      response.statusCode = 401;
      response.end(JSON.stringify({ error: "synthetic-private-error-must-not-display" }));
    }
  });
  await new Promise<void>((resolve) => provider.listen(0, "127.0.0.1", resolve));
  const address = provider.address();
  if (!address || typeof address === "string") throw new Error("Missing local provider address");
  try {
    app = await startApp(workspace);
    await page.goto(new URL("settings", app.url).toString());
    const before = JSON.parse(
      await (await page.request.get(new URL("api/app/GetConfig", app.url).toString())).json(),
    );
    await page.getByRole("button", { name: "Sonarr and Radarr", exact: true }).click();
    await page
      .getByLabel("Sonarr primary instance URL", { exact: true })
      .fill(`http://127.0.0.1:${address.port}/draft`);
    const key = page.getByLabel("Sonarr primary instance API key", { exact: true });
    await key.fill("synthetic-draft-key");
    const action = page.getByRole("button", {
      name: "Test connection to Sonarr primary instance",
      exact: true,
    });
    await action.click();
    const result = page
      .getByRole("status")
      .filter({ hasText: "authenticated API v3 status response" });
    await expect(result).toBeVisible();
    await key.fill("synthetic-rejected-key");
    await expect(result).toHaveCount(0);
    await action.click();
    await expect(
      page.getByRole("status").filter({ hasText: "HTTP 401 (Unauthorized)" }),
    ).toBeVisible();
    await expect(page.getByText("synthetic-private-error-must-not-display")).toHaveCount(0);
    await page.getByRole("button", { name: "Image Hosting", exact: true }).click();
    const lostimg = page.getByRole("region", { name: "Lostimg", exact: true });
    await expect(
      lostimg.getByText(/Connection test unavailable:.*not yet been verified/),
    ).toBeVisible();
    await expect(lostimg.getByRole("button", { name: /Test connection/ })).toHaveCount(0);
    const imgbb = page.getByRole("region", { name: "imgbb connection", exact: true });
    await expect(
      imgbb.getByText(/Connection test unavailable:.*only uploads images/),
    ).toBeVisible();
    await expect(imgbb.getByRole("button", { name: /Test connection/ })).toHaveCount(0);
    await page.getByLabel("Image host priority 1", { exact: true }).selectOption("pixhost");
    await expect(
      page.getByRole("button", { name: "Test connection to pixhost image hosting", exact: true }),
    ).toBeVisible();
    const after = JSON.parse(
      await (await page.request.get(new URL("api/app/GetConfig", app.url).toString())).json(),
    );
    expect(after.ArrIntegration.SonarrURL).toBe(before.ArrIntegration.SonarrURL);
    expect(after.ArrIntegration.SonarrAPIKey).toBe(before.ArrIntegration.SonarrAPIKey);
    expect(requests).toHaveLength(2);
    expect(workspace.fake.counters.trackerUploads).toBe(0);
    expect(workspace.fake.counters.imageUploads).toBe(0);
    expect(workspace.fake.counters.clientInjections).toBe(0);
  } finally {
    await app?.stop();
    await new Promise<void>((resolve, reject) =>
      provider.close((error) => (error ? reject(error) : resolve())),
    );
    await workspace.cleanup();
  }
});
