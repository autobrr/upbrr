// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { defineConfig } from "vitest/config";

export default defineConfig({
  test: {
    environment: "node",
    include: ["e2e/*.spec.ts"],
    testTimeout: 60_000,
    maxWorkers: 3,
    reporters: ["default"],
  },
});
