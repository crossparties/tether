import { expect, test, type Page } from '@playwright/test';
import AxeBuilder from '@axe-core/playwright';
import { spawn, type ChildProcess } from 'node:child_process';
import fs from 'node:fs/promises';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';

const TETHER_BIN = '/tmp/tether-e2e';

interface TestEnv {
  workspace: string;
  homeDir: string;
  bootstrapUrl: string;
  baseUrl: string;
  aiBaseUrl: string;
  cleanup: () => Promise<void>;
}

function stripAnsi(raw: string): string {
  return raw.replace(/\u001b\[[0-9;]*m/g, '');
}

async function startMockAIServer(): Promise<{ url: string; close: () => Promise<void> }> {
  const srv = http.createServer(async (req, res) => {
    const reqUrl = req.url ?? '/';
    if (req.method === 'GET' && (reqUrl.includes('/models') || reqUrl.includes('/tags') || reqUrl.includes('/balance'))) {
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ data: [{ id: 'deepseek-chat' }], models: [{ name: 'deepseek-chat' }] }));
      return;
    }

    if (req.method === 'POST' && reqUrl.includes('/chat/completions')) {
      const chunks: Buffer[] = [];
      for await (const ch of req) chunks.push(ch as Buffer);
      const rawBody = Buffer.concat(chunks).toString('utf8');
      let parsed: {
        stream?: boolean;
        messages?: Array<{ role?: string; content?: string; tool_call_id?: string }>;
      } = {};
      try {
        parsed = JSON.parse(rawBody);
      } catch {
        // ignore parse errors
      }

      const msgs = parsed.messages ?? [];
      const joined = JSON.stringify(msgs);
      const lastUserIdx = msgs.map((m) => m.role).lastIndexOf('user');
      const turnToolCount = msgs.slice(lastUserIdx + 1).filter((m) => m.role === 'tool').length;
      const lastUserText = lastUserIdx >= 0 ? String(msgs[lastUserIdx]?.content ?? '') : '';

      // Live activity + active prompt flow
      if (lastUserText.includes('LIVE_ACTIVITY_FLOW')) {
        if (turnToolCount === 0) {
          res.writeHead(200, { 'Content-Type': 'application/json' });
          res.end(
            JSON.stringify({
              choices: [
                {
                  message: {
                    role: 'assistant',
                    content: '',
                    tool_calls: [
                      {
                        id: 'tc_live_read_1',
                        type: 'function',
                        function: {
                          name: 'read_file',
                          arguments: JSON.stringify({ path: 'config.txt' }),
                        },
                      },
                    ],
                  },
                  finish_reason: 'tool_calls',
                },
              ],
              usage: { prompt_tokens: 70, completion_tokens: 12 },
            })
          );
          return;
        }
        await new Promise((r) => setTimeout(r, 900));
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(
          JSON.stringify({
            choices: [
              {
                message: { role: 'assistant', content: 'LIVE_ACTIVITY_FINISHED_OK' },
                finish_reason: 'stop',
              },
            ],
            usage: { prompt_tokens: 85, completion_tokens: 10 },
          })
        );
        return;
      }

      // Non-blocking stuck_detection soft pause + one-click "Lanjutkan" recovery flow
      if (lastUserText.includes('STUCK_PAUSE_FLOW')) {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(
          JSON.stringify({
            choices: [
              {
                message: {
                  role: 'assistant',
                  content: '',
                  tool_calls: [
                    {
                      id: `tc_stuck_${turnToolCount + 1}`,
                      type: 'function',
                      function: {
                        name: 'read_file',
                        arguments: JSON.stringify({ path: 'config.txt' }),
                      },
                    },
                  ],
                },
                finish_reason: 'tool_calls',
              },
            ],
            usage: { prompt_tokens: 90, completion_tokens: 12 },
          })
        );
        return;
      }

      if (
        lastUserText.toLowerCase().includes('continue') &&
        lastUserText.includes('Previous turn paused because you repeated')
      ) {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(
          JSON.stringify({
            choices: [
              {
                message: { role: 'assistant', content: 'STUCK_RECOVERED_OK' },
                finish_reason: 'stop',
              },
            ],
            usage: { prompt_tokens: 110, completion_tokens: 10 },
          })
        );
        return;
      }

      // Slow turn flow for Queue Follow-Up & Stop testing
      if (lastUserText.includes('SLOW_QUEUE_FLOW')) {
        await new Promise((r) => setTimeout(r, 900));
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(
          JSON.stringify({
            choices: [
              {
                message: { role: 'assistant', content: 'SLOW_TURN_FINISHED_OK' },
                finish_reason: 'stop',
              },
            ],
            usage: { prompt_tokens: 60, completion_tokens: 10 },
          })
        );
        return;
      }

      if (lastUserText.includes('FOLLOWUP_QUEUED_ITEM')) {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(
          JSON.stringify({
            choices: [
              {
                message: { role: 'assistant', content: 'FOLLOWUP_DISPATCHED_OK' },
                finish_reason: 'stop',
              },
            ],
            usage: { prompt_tokens: 65, completion_tokens: 10 },
          })
        );
        return;
      }

      // /btw isolated side-chat
      if (joined.includes('isolated, read-only /btw') || lastUserText.includes('/btw')) {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(
          JSON.stringify({
            choices: [
              {
                message: { role: 'assistant', content: 'BTW_ANSWER_OK: config.txt holds active version.' },
                finish_reason: 'stop',
              },
            ],
            usage: { prompt_tokens: 45, completion_tokens: 12 },
          })
        );
        return;
      }

      // Destructive shell command rejection flow (check current turn first)
      if (lastUserText.includes('DESTRUCTIVE_CMD_FLOW')) {
        if (turnToolCount === 0) {
          res.writeHead(200, { 'Content-Type': 'application/json' });
          res.end(
            JSON.stringify({
              choices: [
                {
                  message: {
                    role: 'assistant',
                    content: 'Removing temporary build output.',
                    tool_calls: [
                      {
                        id: 'tc_rm_1',
                        type: 'function',
                        function: {
                          name: 'run_command',
                          arguments: JSON.stringify({ command: 'rm -rf ./tmp-build' }),
                        },
                      },
                    ],
                  },
                  finish_reason: 'tool_calls',
                },
              ],
              usage: { prompt_tokens: 120, completion_tokens: 18 },
            })
          );
          return;
        }
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(
          JSON.stringify({
            choices: [
              {
                message: {
                  role: 'assistant',
                  content: joined.includes('keep tmp-build')
                    ? 'Understood — keeping tmp-build untouched.'
                    : 'Action cancelled safely.',
                },
                finish_reason: 'stop',
              },
            ],
            usage: { prompt_tokens: 150, completion_tokens: 12 },
          })
        );
        return;
      }

      // Guarded write_file SSE stream flow (two-step approval: blocked -> granted -> repeat write)
      if (lastUserText.includes('UPDATE_CONFIG_FLOW')) {
        if (turnToolCount === 0) {
          if (parsed.stream) {
            res.writeHead(200, { 'Content-Type': 'text/event-stream' });
            const sseChunks = [
              'data: {"choices":[{"delta":{"content":"Review summary:\\n\\n| Key | Value |\\n| --- | --- |\\n| Target | `config.txt` |\\n\\n```ts\\nconst next = 2;\\n```\\n"}}]}\n\n',
              'data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"tc_write_1","type":"function","function":{"name":"write_file","arguments":"{\\"path\\":\\"config.txt\\",\\"content\\":\\"v2-updated\\\\n\\"}"}}]}}]}\n\n',
              'data: {"choices":[{"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":140,"completion_tokens":24,"prompt_cache_hit_tokens":90,"prompt_cache_miss_tokens":50}}\n\n',
              'data: [DONE]\n\n',
            ];
            for (const c of sseChunks) res.write(c);
            res.end();
            return;
          }
          res.writeHead(200, { 'Content-Type': 'application/json' });
          res.end(
            JSON.stringify({
              choices: [
                {
                  message: {
                    role: 'assistant',
                    content: 'Updating config.txt now.',
                    tool_calls: [
                      {
                        id: 'tc_write_1',
                        type: 'function',
                        function: {
                          name: 'write_file',
                          arguments: JSON.stringify({ path: 'config.txt', content: 'v2-updated\n' }),
                        },
                      },
                    ],
                  },
                  finish_reason: 'tool_calls',
                },
              ],
              usage: { prompt_tokens: 140, completion_tokens: 24 },
            })
          );
          return;
        }
        if (turnToolCount === 1) {
          res.writeHead(200, { 'Content-Type': 'application/json' });
          res.end(
            JSON.stringify({
              choices: [
                {
                  message: {
                    role: 'assistant',
                    content: '',
                    tool_calls: [
                      {
                        id: 'tc_write_2',
                        type: 'function',
                        function: {
                          name: 'write_file',
                          arguments: JSON.stringify({ path: 'config.txt', content: 'v2-updated\n' }),
                        },
                      },
                    ],
                  },
                  finish_reason: 'tool_calls',
                },
              ],
              usage: { prompt_tokens: 165, completion_tokens: 18, prompt_cache_hit_tokens: 130, prompt_cache_miss_tokens: 35 },
            })
          );
          return;
        }
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(
          JSON.stringify({
            choices: [
              {
                message: { role: 'assistant', content: 'Config updated cleanly to v2.' },
                finish_reason: 'stop',
              },
            ],
            usage: { prompt_tokens: 180, completion_tokens: 14, prompt_cache_hit_tokens: 140, prompt_cache_miss_tokens: 40 },
          })
        );
        return;
      }

      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(
        JSON.stringify({
          choices: [
            {
              message: { role: 'assistant', content: 'Hello from mock Tether AI.' },
              finish_reason: 'stop',
            },
          ],
          usage: { prompt_tokens: 80, completion_tokens: 8 },
        })
      );
      return;
    }

    res.writeHead(404, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ error: 'not found' }));
  });

  await new Promise<void>((resolve) => srv.listen(0, '127.0.0.1', () => resolve()));
  const addr = srv.address();
  const port = typeof addr === 'object' && addr ? addr.port : 0;
  return {
    url: `http://127.0.0.1:${port}`,
    close: () => new Promise<void>((resolve) => srv.close(() => resolve())),
  };
}

async function startTetherTestEnv(options: { preseedKey?: boolean } = {}): Promise<TestEnv> {
  const ai = await startMockAIServer();
  const tmpRoot = await fs.mkdtemp(path.join(os.tmpdir(), 'tether-pw-'));
  const homeDir = path.join(tmpRoot, 'home');
  const configDir = path.join(homeDir, '.config', 'tether');
  const workspace = path.join(tmpRoot, 'workspace');

  await fs.mkdir(configDir, { recursive: true });
  await fs.mkdir(path.join(workspace, 'src'), { recursive: true });
  await fs.writeFile(path.join(workspace, 'README.md'), '# Demo Workspace\n');
  await fs.writeFile(path.join(workspace, 'config.txt'), 'v1-initial\n');
  await fs.writeFile(path.join(workspace, 'src', 'main.ts'), 'export const version = 1;\n');

  if (options.preseedKey) {
    await fs.writeFile(
      path.join(configDir, 'credentials.json'),
      JSON.stringify({
        deepseek: [
          {
            id: 'e2e-primary',
            label: 'E2E Mock',
            api_key: 'sk-mock-e2e-key',
            base_url: `${ai.url}/chat/completions`,
            model: 'deepseek-chat',
            priority: 1,
            enabled: true,
          },
        ],
      })
    );
  }

  let child: ChildProcess | null = null;
  let bootstrapUrl = '';

  const args = [
    'web',
    '--port',
    '0',
    '--no-browser',
    '--provider',
    'deepseek',
    '--model',
    'deepseek-chat',
    '--base-url',
    `${ai.url}/chat/completions`,
  ];

  child = spawn(TETHER_BIN, args, {
    cwd: workspace,
    env: {
      ...process.env,
      HOME: homeDir,
      XDG_CONFIG_HOME: path.join(homeDir, '.config'),
      NO_COLOR: '1',
      DEEPSEEK_API_KEY: options.preseedKey ? 'sk-mock-e2e-key' : '',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });

  bootstrapUrl = await new Promise<string>((resolve, reject) => {
    let acc = '';
    const timer = setTimeout(() => {
      reject(new Error(`Timed out waiting for tether web Bootstrap URL. Output:\n${acc}`));
    }, 15_000);

    const onData = (buf: Buffer) => {
      acc += stripAnsi(buf.toString('utf8'));
      const m = acc.match(/Bootstrap URL:\s*(http:\/\/127\.0\.0\.1:\d+\/\?token=[a-f0-9]+|http:\/\/127\.0\.0\.1:\d+\/auth\?token=[a-f0-9]+)/);
      if (m) {
        clearTimeout(timer);
        resolve(m[1]);
      }
    };

    child!.stdout?.on('data', onData);
    child!.stderr?.on('data', onData);
    child!.on('exit', (code) => {
      clearTimeout(timer);
      reject(new Error(`tether web exited prematurely (${code}). Output:\n${acc}`));
    });
  });

  const baseUrl = new URL(bootstrapUrl).origin;

  return {
    workspace,
    homeDir,
    bootstrapUrl,
    baseUrl,
    aiBaseUrl: `${ai.url}/chat/completions`,
    cleanup: async () => {
      if (child && !child.killed) {
        child.kill('SIGTERM');
        await new Promise<void>((resolve) => {
          const t = setTimeout(() => {
            try {
              child?.kill('SIGKILL');
            } catch {
              // ignore
            }
            resolve();
          }, 2000);
          child!.once('exit', () => {
            clearTimeout(t);
            resolve();
          });
        });
      }
      await ai.close();
      await fs.rm(tmpRoot, { recursive: true, force: true });
    },
  };
}

function attachRuntimeGuards(page: Page) {
  const consoleErrors: string[] = [];
  const pageErrors: string[] = [];
  const server5xx: string[] = [];

  page.on('console', (msg) => {
    if (msg.type() === 'error') {
      consoleErrors.push(msg.text());
    }
  });
  page.on('pageerror', (err) => {
    pageErrors.push(err.message);
  });
  page.on('response', (resp) => {
    if (resp.status() >= 500) {
      server5xx.push(`${resp.status()} ${resp.url()}`);
    }
  });

  return {
    assertClean: () => {
      expect(pageErrors, `Uncaught page errors: ${pageErrors.join(' | ')}`).toEqual([]);
      expect(consoleErrors, `Console errors: ${consoleErrors.join(' | ')}`).toEqual([]);
      expect(server5xx, `HTTP 5xx responses: ${server5xx.join(' | ')}`).toEqual([]);
    },
  };
}

async function assertNoAxeViolations(page: Page, contextLabel: string) {
  const res = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag22aa']).analyze();
  const formatted = res.violations.map(
    (v) => `[${v.impact}] ${v.id}: ${v.help} (${v.nodes.map((n) => n.target.join(' ')).join('; ')})`
  );
  expect(formatted, `Axe accessibility violations on ${contextLabel}`).toEqual([]);
}

test.describe('Tether Web UI End-to-End (Firefox)', () => {
  test('F01: Onboarding Simple default, QuickSetupCard, and Settings Key setup', async ({ page }) => {
    const env = await startTetherTestEnv({ preseedKey: false });
    const guards = attachRuntimeGuards(page);
    try {
      await page.goto(env.bootstrapUrl, { waitUntil: 'networkidle' });

      // Full-featured UI is active by default: Plan, Code & Review visible, Workspace drawer closed
      await expect(page.getByRole('tab', { name: 'Plan', exact: true })).toBeVisible();
      await expect(page.getByRole('tab', { name: 'Code', exact: true })).toBeVisible();
      await expect(page.getByRole('tab', { name: 'Review', exact: true })).toBeVisible();
      await expect(page.getByRole('complementary', { name: 'Workspace Panel' })).toHaveCount(0);

      // QuickSetupCard is visible cleanly on first-run empty workspace
      await expect(page.getByText('Get Started in 30 Seconds')).toBeVisible();

      // Open Settings -> AI Models & Keys, save DeepSeek key against local mock endpoint
      await page.getByRole('button', { name: 'Settings' }).click();
      await expect(page.getByRole('heading', { name: /AI Models & API Keys/i })).toBeVisible();

      await page.getByLabel('Provider').selectOption('deepseek');
      await page.getByLabel('API Key').fill('sk-mock-ui-key');
      const endpointInput = page.getByLabel('Custom Endpoint URL');
      if (!(await endpointInput.isVisible())) {
        await page.locator('details summary', { hasText: 'Key Pool & Failover Options' }).click();
      }
      await endpointInput.fill(env.aiBaseUrl);
      await page.getByRole('button', { name: 'Verify & Save Key' }).click();
      await expect(page.getByText(/Verified 1 key\(s\) successfully/i)).toBeVisible();
      await expect(page.getByText(/Saved Credentials \(1\)/i)).toBeVisible();

      // Return to Chat and verify Setup AI key alert disappeared & Workspace button opens all sections
      await page.getByRole('button', { name: 'Back to Chat' }).click();
      await expect(page.getByRole('button', { name: 'Set up AI Key' })).toHaveCount(0);

      await page.getByRole('button', { name: 'Workspace', exact: true }).click();
      const drawerTabs = page.getByRole('tablist', { name: 'Workspace Sections' });
      await expect(drawerTabs).toBeVisible();
      await expect(drawerTabs.getByRole('tab', { name: 'Files' })).toBeVisible();
      await expect(drawerTabs.getByRole('tab', { name: 'Changes' })).toBeVisible();
      await expect(drawerTabs.getByRole('tab', { name: 'Plan' })).toBeVisible();
      await expect(drawerTabs.getByRole('tab', { name: 'Terminal' })).toBeVisible();

      guards.assertClean();
    } finally {
      await env.cleanup();
    }
  });

  test('F02/F03/F04: File Inspector, Plan->Code workflow, Guarded SSE Approval, Destructive Reject, & 1-Click Undo', async ({
    page,
  }) => {
    const env = await startTetherTestEnv({ preseedKey: true });
    const guards = attachRuntimeGuards(page);
    try {
      await page.goto(env.bootstrapUrl, { waitUntil: 'networkidle' });

      // F02: Switch to Plan mode and test PlannerTab + Decisions
      await page.getByRole('tab', { name: 'Plan', exact: true }).click();
      await page.getByRole('button', { name: 'Workspace', exact: true }).click();
      await page.getByRole('tablist', { name: 'Workspace Sections' }).getByRole('tab', { name: 'Plan' }).click();
      await expect(page.locator('.cm-editor')).toBeVisible({ timeout: 15_000 });
      await page.locator('.cm-content').click();
      await page.keyboard.type('# Build Plan\n\n1. Update config.txt safely.\n');
      await page.getByRole('button', { name: 'Start Building' }).click();
      await expect(page.getByRole('tab', { name: 'Code', exact: true })).toHaveAttribute('aria-selected', 'true');

      // Decisions sub-tab
      await page.getByRole('tab', { name: /Decisions/i }).click();
      await page.getByRole('button', { name: '+ Add Entry' }).click();
      await page.getByPlaceholder('Decision statement').fill('Use SQLite WAL mode');
      await page.getByRole('button', { name: 'Save Entry' }).click();
      await expect(page.getByText('Use SQLite WAL mode')).toBeVisible();

      // F03-H1: File Inspector -> Back -> Set config.txt to Guarded
      await page.getByRole('tablist', { name: 'Workspace Sections' }).getByRole('tab', { name: 'Files' }).click();
      await page.getByTitle('Inspect config.txt').click();
      await expect(page.locator('.cm-editor')).toContainText('v1-initial');
      await page.getByRole('button', { name: 'All Files' }).click();
      await page.getByLabel('Access mode for config.txt').selectOption('guarded');
      await expect(page.getByLabel('Access mode for config.txt')).toHaveValue('guarded');

      // Close drawer cleanly to verify centered chat + SSE streamed Markdown table + ApprovalCard
      await page.getByRole('button', { name: 'Close workspace panel' }).click();
      const composer = page.getByLabel('Message Tether');
      await composer.fill('UPDATE_CONFIG_FLOW');
      await page.getByRole('button', { name: 'Send', exact: true }).click();

      // Verify streamed GFM table and code block + Guarded ApprovalCard (Approve Once & Allow Folder shown)
      await expect(page.locator('.md-body table')).toBeVisible({ timeout: 15_000 });
      await expect(page.getByText('write_file', { exact: true })).toBeVisible();
      await expect(page.locator('.live-act')).toContainText('Awaiting approval: write_file config.txt');
      await expect(page.getByRole('button', { name: /Allow Folder/i })).toBeVisible();
      await page.getByRole('button', { name: /Approve Once/i }).click();

      await expect(page.getByText('Config updated cleanly to v2.')).toBeVisible({ timeout: 15_000 });
      expect(await fs.readFile(path.join(env.workspace, 'config.txt'), 'utf8')).toBe('v2-updated\n');

      // F04-H1: Inline Undo Last Turn restores disk state cleanly
      await expect(page.getByRole('button', { name: 'Undo Last Turn' })).toBeVisible();
      await page.getByRole('button', { name: 'Undo Last Turn' }).click();
      await expect(page.getByText(/Restored changes from turn/i)).toBeVisible();
      expect(await fs.readFile(path.join(env.workspace, 'config.txt'), 'utf8')).toBe('v1-initial\n');

      // F03-N1: Destructive run_command guardrail hides Folder/Prefix & Session grants
      await composer.fill('DESTRUCTIVE_CMD_FLOW');
      await page.getByRole('button', { name: 'Send', exact: true }).click();
      await expect(page.getByText('DESTRUCTIVE', { exact: true })).toBeVisible({ timeout: 15_000 });
      await expect(page.getByText(/exact one-shot approval only/i)).toBeVisible();
      await expect(page.getByRole('button', { name: /Allow Folder|Allow Prefix/i })).toHaveCount(0);
      await expect(page.getByRole('button', { name: /Allow Session/i })).toHaveCount(0);

      await page.getByLabel('Rejection guidance').fill('keep tmp-build');
      await page.getByRole('button', { name: 'Reject', exact: true }).click();
      await expect(page.getByText(/keeping tmp-build untouched/i)).toBeVisible({ timeout: 15_000 });

      guards.assertClean();
    } finally {
      await env.cleanup();
    }
  });

  test('F05 & F06: Expert Opt-In, Modal Focus Trap, Lazy Terminal, Doctor, Responsive Viewports (375–1440px), and WCAG AA Axe Scans', async ({
    page,
  }) => {
    const env = await startTetherTestEnv({ preseedKey: true });
    const guards = attachRuntimeGuards(page);
    try {
      await page.goto(env.bootstrapUrl, { waitUntil: 'networkidle' });

      // Axe WCAG 2.2 AA scan in default Chat (Mocha)
      await assertNoAxeViolations(page, 'Chat (Mocha)');
      await expect(page.getByRole('tab', { name: 'Review', exact: true })).toBeVisible();
      await expect(page.getByRole('button', { name: /ctx/i })).toBeVisible();

      // Open Command Palette via button, verify role=dialog, Tab focus trap, and Escape focus restore
      const paletteTrigger = page.getByTitle('Command Palette (Ctrl+K)');
      await paletteTrigger.click();
      const dialog = page.getByRole('dialog', { name: 'Command Palette' });
      await expect(dialog).toBeVisible();
      await assertNoAxeViolations(page, 'Command Palette Modal');

      await page.keyboard.press('Tab');
      const focusInsideDialog = await dialog.evaluate((el) => el.contains(document.activeElement));
      expect(focusInsideDialog).toBe(true);

      await page.keyboard.press('Escape');
      await expect(dialog).toHaveCount(0);
      await expect(paletteTrigger).toBeFocused();

      // Test /btw ephemeral side-chat
      await page.getByRole('button', { name: '/btw' }).click();
      await page.getByLabel('Ask side question').fill('What is inside config.txt?');
      await page.getByRole('button', { name: 'Ask', exact: true }).click();
      await expect(page.getByText(/BTW_ANSWER_OK/i)).toBeVisible({ timeout: 15_000 });
      await page.getByRole('complementary', { name: 'Read-Only Side Chat' }).getByRole('button', { name: /Close/i }).click();

      // Open Workspace Drawer in Expert Mode -> check Terminal lazy load + Axe scan
      await page.getByRole('button', { name: 'Workspace', exact: true }).click();
      const wsTabs = page.getByRole('tablist', { name: 'Workspace Sections' });
      await expect(wsTabs.getByRole('tab', { name: 'Terminal' })).toBeVisible();
      await assertNoAxeViolations(page, 'Expert Workspace + Drawer (Mocha)');

      await wsTabs.getByRole('tab', { name: 'Terminal' }).click();
      await expect(page.locator('.xterm')).toBeVisible({ timeout: 15_000 });

      // Responsive viewport check across 375px, 768px, 1024px, 1440px (Chat + Drawer)
      for (const vp of [
        { width: 375, height: 812 },
        { width: 768, height: 1024 },
        { width: 1024, height: 768 },
        { width: 1440, height: 900 },
      ]) {
        await page.setViewportSize(vp);
        const overflow = await page.evaluate(
          () => document.documentElement.scrollWidth - window.innerWidth
        );
        expect(overflow, `Horizontal overflow at ${vp.width}x${vp.height} (Chat+Drawer)`).toBeLessThanOrEqual(0);
      }

      // Reset desktop viewport, open Settings, run System Doctor, switch to Latte Light theme & run Axe + Responsive checks
      await page.setViewportSize({ width: 1280, height: 800 });
      await page.getByRole('button', { name: 'Settings' }).click();
      await expect(page.getByRole('navigation', { name: 'Settings Categories' })).toBeVisible();
      await assertNoAxeViolations(page, 'Settings View (Mocha)');

      await page.getByRole('button', { name: 'System Doctor' }).click();
      await page.getByRole('button', { name: 'Run Diagnostics' }).click();
      await expect(page.getByText(/passed/i)).toBeVisible({ timeout: 15_000 });

      await page.getByRole('button', { name: 'General & Workspace' }).click();
      await page.getByRole('button', { name: /Latte \(Light\)/i }).click();
      await assertNoAxeViolations(page, 'Settings View (Latte Light)');

      for (const vp of [
        { width: 375, height: 812 },
        { width: 768, height: 1024 },
        { width: 1024, height: 768 },
        { width: 1440, height: 900 },
      ]) {
        await page.setViewportSize(vp);
        const overflow = await page.evaluate(
          () => document.documentElement.scrollWidth - window.innerWidth
        );
        expect(overflow, `Horizontal overflow at ${vp.width}x${vp.height} (Settings Latte)`).toBeLessThanOrEqual(0);
      }

      await page.getByRole('button', { name: 'Back to Chat' }).click();
      await page.setViewportSize({ width: 1280, height: 800 });
      await assertNoAxeViolations(page, 'Expert Chat (Latte Light)');

      guards.assertClean();
    } finally {
      await env.cleanup();
    }
  });

  test('F07: Queue Follow-Up auto-flush, Stop preserves queue, and Empty Thread switch', async ({ page }) => {
    const env = await startTetherTestEnv({ preseedKey: true });
    const guards = attachRuntimeGuards(page);
    try {
      await page.goto(env.bootstrapUrl, { waitUntil: 'networkidle' });
      const composer = page.getByLabel('Message Tether');

      // 1. Start slow turn, queue a follow-up via button click, verify auto-flush delivers both replies
      await composer.fill('SLOW_QUEUE_FLOW');
      await page.getByRole('button', { name: 'Send', exact: true }).click();
      const qBtn = page.getByRole('button', { name: 'Queue Follow-Up', exact: true });
      await expect(qBtn).toBeVisible();

      await composer.fill('FOLLOWUP_QUEUED_ITEM');
      await expect(qBtn).toBeEnabled();
      await qBtn.click();
      await expect(page.locator('.queue-bar')).toContainText('FOLLOWUP_QUEUED_ITEM');

      await expect(page.getByText('SLOW_TURN_FINISHED_OK')).toBeVisible({ timeout: 15_000 });
      await expect(page.getByText('FOLLOWUP_DISPATCHED_OK')).toBeVisible({ timeout: 15_000 });

      // 2. Stop preserves queued follow-up so user can send it manually
      await composer.fill('SLOW_QUEUE_FLOW');
      await page.getByRole('button', { name: 'Send', exact: true }).click();
      await expect(qBtn).toBeVisible();
      await composer.fill('FOLLOWUP_QUEUED_ITEM');
      await qBtn.click();
      await expect(page.locator('.queue-bar')).toContainText('FOLLOWUP_QUEUED_ITEM');
      await page.getByRole('button', { name: 'Stop', exact: true }).click();
      await expect(page.locator('.queue-bar')).toContainText('FOLLOWUP_QUEUED_ITEM');
      await page.getByRole('button', { name: 'Send queued message now' }).click();
      await expect(page.getByText('FOLLOWUP_DISPATCHED_OK').last()).toBeVisible({ timeout: 15_000 });

      // 3. Create a brand new empty thread via + Thread and confirm old timeline is cleared
      await page.getByRole('button', { name: 'Thread', exact: true }).click();
      await page.getByPlaceholder('Thread title…').fill('Empty Thread');
      await page.getByRole('button', { name: 'Create', exact: true }).click();
      await expect(page.getByText('SLOW_TURN_FINISHED_OK')).toHaveCount(0);

      // Switch back to first thread then back to Empty Thread -> Empty Thread stays empty!
      const sel = page.getByLabel('Conversation Thread');
      const opts = await sel.locator('option').evaluateAll((els) => els.map((o) => (o as HTMLOptionElement).value));
      expect(opts.length).toBeGreaterThanOrEqual(2);
      const emptyId = await sel.inputValue();
      const nonEmptyId = opts.find((v) => v !== emptyId)!;
      await sel.selectOption(nonEmptyId);
      await expect(page.getByText('SLOW_TURN_FINISHED_OK')).toBeVisible({ timeout: 10_000 });
      await sel.selectOption(emptyId);
      await expect(page.getByText('SLOW_TURN_FINISHED_OK')).toHaveCount(0);

      guards.assertClean();
    } finally {
      await env.cleanup();
    }
  });

  test('F08: Live Active Prompt + Action Telemetry and Non-Blocking Loop Pause + Resume', async ({ page }) => {
    const env = await startTetherTestEnv({ preseedKey: true });
    const guards = attachRuntimeGuards(page);
    try {
      await page.goto(env.bootstrapUrl, { waitUntil: 'networkidle' });
      await expect(page).toHaveTitle('Tether v0.4.0');

      const composer = page.getByLabel('Message Tether');

      // 1. Live active prompt + real action status replaces hardcoded "Agent is working"
      await composer.fill('LIVE_ACTIVITY_FLOW');
      await page.getByRole('button', { name: 'Send', exact: true }).click();
      const liveStatus = page.locator('.live-status');
      await expect(liveStatus).toBeVisible({ timeout: 5_000 });
      await expect(liveStatus).toContainText('LIVE_ACTIVITY_FLOW');
      await expect(page.getByText('Agent is working')).toHaveCount(0);
      await expect(page.getByText('LIVE_ACTIVITY_FINISHED_OK')).toBeVisible({ timeout: 15_000 });

      // 2. Repeating loop triggers non-blocking yellow Paused card (not hard Error) + one-click Continue
      await composer.fill('STUCK_PAUSE_FLOW');
      await page.getByRole('button', { name: 'Send', exact: true }).click();
      const pausedCard = page.locator('.msg-paused');
      await expect(pausedCard).toBeVisible({ timeout: 15_000 });
      await expect(pausedCard).toContainText('Paused');
      await expect(pausedCard).toContainText('read_file');
      await expect(pausedCard).toContainText('3×');
      await expect(page.locator('.msg-err')).toHaveCount(0);
      await assertNoAxeViolations(page, 'Paused Loop Recovery Card (Mocha)');

      // 3. Clicking "Continue" delivers corrective tail notice and recovers cleanly
      await pausedCard.getByRole('button', { name: 'Continue', exact: true }).click();
      await expect(page.getByText('STUCK_RECOVERED_OK')).toBeVisible({ timeout: 15_000 });

      guards.assertClean();
    } finally {
      await env.cleanup();
    }
  });

  test('F09: Reusable PaginationBar (FilesTab load-more, @file server search, and WCAG AA)', async ({ page }) => {
    const env = await startTetherTestEnv({ preseedKey: true });
    const guards = attachRuntimeGuards(page);
    try {
      // Seed 115 files under bulk/ so Mounted exceeds the default page size (100)
      const bulkDir = path.join(env.workspace, 'bulk');
      await fs.mkdir(bulkDir, { recursive: true });
      await Promise.all(
        Array.from({ length: 115 }, (_, i) =>
          fs.writeFile(path.join(bulkDir, `item_${String(i).padStart(3, '0')}.txt`), `bulk file ${i}\n`)
        )
      );

      await page.goto(env.bootstrapUrl, { waitUntil: 'networkidle' });

      // 1. Open Workspace Files panel and verify PaginationBar shows page 1 (100 of >115)
      await page.getByRole('button', { name: /^Workspace/ }).click();
      const pgNav = page.getByRole('navigation', { name: 'Load more files' });
      await expect(pgNav).toBeVisible({ timeout: 5_000 });
      await expect(pgNav).toContainText(/Showing 100 of \d+ files/);
      await assertNoAxeViolations(page, 'FilesTab PaginationBar (Mocha)');

      // 2. Click "Load more files" and verify remaining files load cleanly
      await pgNav.getByRole('button', { name: /Load more files/ }).click();
      await expect(pgNav).toHaveCount(0, { timeout: 5_000 });
      await expect(page.getByText('item_114.txt')).toBeVisible();

      // 3. Verify @file server-backed search locates item_114.txt cleanly
      const composer = page.getByLabel('Message Tether');
      await composer.fill('@item_114');
      await expect(page.getByText('bulk/item_114.txt')).toBeVisible({ timeout: 5_000 });

      guards.assertClean();
    } finally {
      await env.cleanup();
    }
  });

  test('F10: Asymmetric User-Right/AI-Left Layout, Process Visibility Modes, and Live Dispatch Inspector', async ({ page }) => {
    const env = await startTetherTestEnv({ preseedKey: true });
    const guards = attachRuntimeGuards(page);
    try {
      await page.goto(env.bootstrapUrl, { waitUntil: 'networkidle' });

      // 1. Open Dispatch Inspector in idle state (replaces hardcoded hint)
      await page.getByRole('button', { name: 'Inspect', exact: true }).click();
      const inspector = page.getByRole('region', { name: 'AI Dispatch Inspector' });
      await expect(inspector).toBeVisible();
      await expect(inspector).toContainText('deepseek-chat');

      // 2. Run a multi-step tool flow and check User right-aligned vs AI left-aligned
      const composer = page.getByLabel('Message Tether');
      await composer.fill('LIVE_ACTIVITY_FLOW');
      await page.getByRole('button', { name: 'Send', exact: true }).click();
      await expect(page.getByText('LIVE_ACTIVITY_FINISHED_OK')).toBeVisible({ timeout: 15_000 });

      const userBubble = page.locator('.msg.user').last();
      const aiBubble = page.locator('.msg.assistant').last();
      const uBox = await userBubble.boundingBox();
      const aBox = await aiBubble.boundingBox();
      expect(uBox).not.toBeNull();
      expect(aBox).not.toBeNull();
      expect(uBox!.x).toBeGreaterThan(aBox!.x + 40);

      // 3. Verify tool-group visible in Compact, hidden in Clean, expanded in Detailed
      const procGroup = page.getByRole('group', { name: 'Process visibility' });
      await expect(page.locator('.tool-group')).toHaveCount(1);
      await procGroup.getByRole('button', { name: 'Clean', exact: true }).click();
      await expect(page.locator('.tool-group')).toHaveCount(0);
      await expect(page.getByText(/background process step\(s\) hidden/)).toBeVisible();
      await procGroup.getByRole('button', { name: 'Detailed', exact: true }).click();
      await expect(page.locator('.tool-group[open]')).toHaveCount(1);

      // 4. Topbar Telemetry Summary Popover -> Open Full Observatory (Usage tab) + Reindex + Mobile overlay check
      await page.getByRole('button', { name: /ctx/i }).click();
      await expect(page.getByText('Context & Cache Summary')).toBeVisible();
      await page.getByRole('button', { name: 'Open Full Observatory', exact: true }).click();

      const usageDrawer = page.getByRole('complementary', { name: 'Workspace Panel' });
      await expect(usageDrawer).toBeVisible();
      await expect(usageDrawer.getByText('Context Anatomy (Last Prompt)')).toBeVisible({ timeout: 5_000 });
      await expect(usageDrawer.getByText('Read Cache Saved')).toBeVisible();
      await expect(usageDrawer.getByText(/SQLite & Cache/)).toBeVisible();
      await usageDrawer.getByRole('button', { name: 'Reindex', exact: true }).click();
      await expect(page.getByText(/Reindexed RepoMap/)).toBeVisible({ timeout: 10_000 });

      await assertNoAxeViolations(page, 'Usage Process Observatory (Mocha)');

      await page.setViewportSize({ width: 375, height: 812 });
      const mobileOverflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
      expect(mobileOverflow, 'Horizontal overflow at 375x812 with Usage Observatory overlay').toBeLessThanOrEqual(0);
      await page.setViewportSize({ width: 1280, height: 800 });

      // 5. Verify /usage slash command appears in composer "/" autocomplete
      await composer.fill('/us');
      await expect(page.getByRole('listbox', { name: 'Slash commands' })).toContainText('/usage');

      await assertNoAxeViolations(page, 'Chat Architecture v2 (Mocha)');

      guards.assertClean();
    } finally {
      await env.cleanup();
    }
  });
});
