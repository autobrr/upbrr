// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { StrictMode } from "react";
import { afterEach, expect, it, vi } from "vitest";
import WebRoot from "./webRoot";
import { authClient, subscribeWebSessionLoss, updateWebCSRFToken } from "./api/client";

vi.mock("./app", () => ({ default: () => <div>Private workspace</div> }));
vi.mock("./api/client", () => ({
  authClient: { status: vi.fn(), logout: vi.fn() },
  initializeWebClient: vi.fn(),
  sessionChangedMessage:
    "Web session changed in another tab. Reload this tab to continue with the active login.",
  subscribeWebSessionLoss: vi.fn(() => vi.fn()),
  updateWebCSRFToken: vi.fn(),
}));

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
});

const signedInStatus = { authenticated: true, csrfToken: "csrf", username: "operator" };

const stubLocation = () => {
  const location = { assign: vi.fn(), reload: vi.fn() };
  vi.stubGlobal("location", location);
  return location;
};

it("asks for the startup status once when the mount effect runs twice", async () => {
  vi.mocked(authClient.status).mockResolvedValue(signedInStatus);
  render(
    <StrictMode>
      <WebRoot />
    </StrictMode>,
  );
  expect(await screen.findByText("Private workspace")).toBeInTheDocument();
  expect(authClient.status).toHaveBeenCalledTimes(1);
});

it("goes to the address Logout returns and clears the token", async () => {
  const location = stubLocation();
  vi.mocked(authClient.status).mockResolvedValue(signedInStatus);
  vi.mocked(authClient.logout).mockResolvedValue({ ok: true, redirect: "/proxy/sign_out" });
  render(<WebRoot />);
  fireEvent.click(await screen.findByRole("button", { name: "Logout" }));

  await waitFor(() => expect(location.assign).toHaveBeenCalledWith("/proxy/sign_out"));
  expect(updateWebCSRFToken).toHaveBeenCalledWith("");
  expect(location.reload).not.toHaveBeenCalled();
});

it("reloads after Logout when no address is returned", async () => {
  const location = stubLocation();
  vi.mocked(authClient.status).mockResolvedValue(signedInStatus);
  vi.mocked(authClient.logout).mockResolvedValue({ ok: true });
  render(<WebRoot />);
  fireEvent.click(await screen.findByRole("button", { name: "Logout" }));

  await waitFor(() => expect(location.reload).toHaveBeenCalledTimes(1));
  expect(updateWebCSRFToken).toHaveBeenCalledWith("");
  expect(location.assign).not.toHaveBeenCalled();
});

it("offers a reload instead of another sign-in when another tab replaces the session", async () => {
  vi.mocked(authClient.status).mockResolvedValue({
    authenticated: true,
    csrfToken: "old-csrf",
    username: "operator",
  });
  render(<WebRoot />);
  expect(await screen.findByText("Private workspace")).toBeInTheDocument();

  const onSessionLoss = vi.mocked(subscribeWebSessionLoss).mock.calls[0][0];
  act(() => onSessionLoss("changed"));

  expect(screen.getByRole("heading", { name: "Session changed" })).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Reload tab" })).toBeInTheDocument();
  expect(screen.queryByRole("heading", { name: "Sign In" })).not.toBeInTheDocument();
  expect(screen.queryByText("Private workspace")).not.toBeInTheDocument();
  expect(updateWebCSRFToken).toHaveBeenCalledWith("");
});
