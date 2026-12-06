import { defineConfig } from '@playwright/test';
import fs from 'node:fs';

process.env.PLAYWRIGHT_BROWSERS_PATH = '0';
const pwHome = '/tmp/pw-home';
fs.mkdirSync(pwHome, { recursive: true });
process.env.HOME = pwHome;

export default defineConfig({
  testDir: './e2e',
  timeout: 45_000,
  expect: {
    timeout: 10_000,
  },
  fullyParallel: false,
  workers: 1,
  reporter: [['list']],
  use: {
    headless: true,
    viewport: { width: 1280, height: 800 },
    trace: 'retain-on-failure',
  },
  projects: [
    {
      name: 'firefox',
      use: {
        browserName: 'firefox',
        headless: true,
      },
    },
  ],
});
