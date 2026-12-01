import { defineConfig, devices } from '@playwright/test';

// Runs against an already running server (`splitshift serve` or the Docker
// image). BASE_URL picks it; PW_CHANNEL can select an installed browser such
// as "msedge" or "chrome" instead of Playwright's bundled Chromium.
const baseURL = process.env.BASE_URL || 'http://localhost:8080';
const channel = process.env.PW_CHANNEL || undefined;

export default defineConfig({
  testDir: './tests',
  outputDir: './test-results',
  timeout: 60_000,
  expect: { timeout: 15_000 },
  fullyParallel: false,
  workers: 1,
  retries: process.env.CI ? 1 : 0,
  forbidOnly: Boolean(process.env.CI),
  reporter: [['list'], ['html', { open: 'never', outputFolder: 'playwright-report' }]],
  use: {
    baseURL,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    acceptDownloads: true,
  },
  projects: [
    {
      name: 'chromium',
      use: { ...devices['Desktop Chrome'], channel },
    },
  ],
});
