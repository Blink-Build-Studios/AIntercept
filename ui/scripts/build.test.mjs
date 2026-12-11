// @vitest-environment node
// The production build (`vite build`, what the API image serves) holds only what
// runs in production: no MSW service worker (Storybook's, from .storybook/public),
// and no module from the mocks, the samples, stories or tests.
import { mkdtempSync, readdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import { build } from "vite";
import { afterAll, beforeAll, expect, test } from "vitest";

const UI = fileURLToPath(new URL("..", import.meta.url));
const out = mkdtempSync(join(tmpdir(), "aintercept-ui-dist-"));
const modules = [];

const files = (dir) =>
  readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
    e.isDirectory() ? files(join(dir, e.name)) : [relative(out, join(dir, e.name))],
  );

beforeAll(async () => {
  await build({
    root: UI,
    logLevel: "silent",
    build: { outDir: out, emptyOutDir: true },
    plugins: [
      {
        name: "record-modules",
        generateBundle() {
          modules.push(...[...this.getModuleIds()].map((id) => relative(UI, id)));
        },
      },
    ],
  });
}, 60_000);

afterAll(() => rmSync(out, { recursive: true, force: true }));

test("the built dist/ has no MSW service worker", () => {
  const built = files(out);
  expect(built).toContain("index.html");
  expect(built.filter((f) => f.endsWith("mockServiceWorker.js"))).toEqual([]);
});

test("the bundle has no mocks, samples, stories or tests", () => {
  expect(modules.some((m) => m.startsWith("src/main.tsx"))).toBe(true);
  const dev = modules.filter((m) =>
    /^src\/api\/(mocks|samples)\/|\.stories\.[jt]sx?$|\.test\.[jt]sx?$|(^|\/)msw(\/|$)/.test(m),
  );
  expect(dev).toEqual([]);
});
