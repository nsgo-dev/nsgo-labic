import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync, existsSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const html = readFileSync(join(root, "index.html"), "utf8");

const metaContent = (attr, name) => {
  const pattern = new RegExp(`<meta\\s+${attr}="${name}"\\s+content="([^"]*)"`, "i");
  const match = html.match(pattern);
  return match ? match[1] : null;
};

const pngSize = (file) => {
  const buffer = readFileSync(join(root, file));
  return { width: buffer.readUInt32BE(16), height: buffer.readUInt32BE(20) };
};

test("document is a well-formed English page", () => {
  assert.match(html, /^<!doctype html>/i);
  assert.match(html, /<html lang="en">/);
  assert.match(html, /<meta charset="utf-8">/);
  assert.match(html, /name="viewport" content="width=device-width, initial-scale=1[^"]*"/);
});

test("title and description meet search and share limits", () => {
  const title = html.match(/<title>([^<]+)<\/title>/);
  assert.ok(title, "title is required");
  assert.ok(title[1].trim().length <= 60, "title is too long");
  const description = metaContent("name", "description");
  assert.ok(description, "meta description is required");
  assert.ok(description.length >= 70 && description.length <= 160, "description length");
});

test("page has exactly one h1 and a sequential heading order", () => {
  const levels = [...html.matchAll(/<h([1-6])[\s>]/g)].map((m) => Number(m[1]));
  assert.equal(levels.filter((level) => level === 1).length, 1);
  let previous = 1;
  for (const level of levels) {
    assert.ok(level <= previous + 1, `heading jumps from h${previous} to h${level}`);
    previous = level;
  }
});

test("canonical and share URLs use the custom domain", () => {
  const canonical = html.match(/<link rel="canonical" href="([^"]+)"/)?.[1];
  assert.equal(canonical, "https://labic.nsgo.dev/");
  assert.equal(metaContent("property", "og:url"), "https://labic.nsgo.dev/");
  assert.equal(metaContent("property", "og:image"), "https://labic.nsgo.dev/og.png");
});

test("social preview tags are complete", () => {
  assert.ok(metaContent("property", "og:title"));
  assert.ok(metaContent("property", "og:description"));
  assert.match(metaContent("property", "og:image") ?? "", /^https:\/\//);
  assert.match(metaContent("property", "og:url") ?? "", /^https:\/\//);
  assert.equal(metaContent("name", "twitter:card"), "summary_large_image");
  assert.match(html.match(/<link rel="canonical" href="([^"]+)"/)?.[1] ?? "", /^https:\/\//);
  assert.ok(metaContent("name", "claude:search"), "search summary is required");
});

test("preview images exist at the expected size", () => {
  assert.deepEqual(pngSize("og.png"), { width: 1200, height: 630 });
  assert.deepEqual(pngSize("preview-desktop.png"), { width: 1440, height: 900 });
  assert.deepEqual(pngSize("preview-mobile.png"), { width: 390, height: 844 });
});

test("every id is unique and every in-page link resolves", () => {
  const ids = [...html.matchAll(/\sid="([^"]+)"/g)].map((m) => m[1]);
  assert.equal(new Set(ids).size, ids.length, "duplicate id");
  for (const [, href] of html.matchAll(/href="#([^"]+)"/g)) {
    assert.ok(ids.includes(href), `missing anchor target #${href}`);
  }
  for (const id of ["how", "compute", "design", "pricing", "faq", "main"]) {
    assert.ok(ids.includes(id), `missing section #${id}`);
  }
});

test("external links are absolute and https", () => {
  const hrefs = [...html.matchAll(/href="([^"]+)"/g)]
    .map((m) => m[1])
    .filter((href) => /^[a-z][a-z0-9+.-]*:/i.test(href) || href.startsWith("//"));
  for (const href of hrefs) {
    assert.match(href, /^https:\/\//, `insecure link ${href}`);
    assert.doesNotMatch(href, /^https:\/\/(localhost|127\.0\.0\.1)/);
  }
});

test("local asset references exist", () => {
  const local = [...html.matchAll(/"(assets\/[^"]+)"/g)].map((m) => m[1]);
  for (const path of local) {
    assert.ok(existsSync(join(root, path)), `missing asset ${path}`);
  }
});

test("no placeholders, local paths, or competitor names", () => {
  assert.doesNotMatch(html, /cirun/i);
  assert.doesNotMatch(html, /TODO|FIXME|lorem ipsum/i);
  assert.doesNotMatch(html, /example\.com|placeholder/i);
  assert.doesNotMatch(html, /\/Users\/|file:\/\//);
  assert.doesNotMatch(html, /https?:\/\/localhost/);
});

test("assets load from the allowed hosts only", () => {
  assert.doesNotMatch(html, /<script\s+src=/i);
  const stylesheets = [...html.matchAll(/<link[^>]+rel="stylesheet"[^>]*href="([^"]+)"/g)].map((m) => m[1]);
  for (const href of stylesheets) {
    assert.match(href, /^https:\/\/fonts\.googleapis\.com\//, `unexpected stylesheet ${href}`);
  }
  const images = [...html.matchAll(/<img\s[^>]*>/g)].map((m) => m[0]);
  for (const image of images) {
    assert.match(image, /\salt="[^"]*"/, "every image needs alt text");
  }
});

test("copy avoids unverifiable numbers and prices", () => {
  const text = html
    .replace(/<style>[\s\S]*?<\/style>/g, " ")
    .replace(/<script>[\s\S]*?<\/script>/g, " ")
    .replace(/<[^>]+>/g, " ");
  assert.doesNotMatch(text, /\$\s?\d/, "do not print prices");
  assert.doesNotMatch(text, /\d+(\.\d+)?\s?%/, "do not print percentages");
  assert.doesNotMatch(text, /\b\d+(\.\d+)?x\b/, "do not print multipliers");
});

test("content is present and the page stays inside the size budget", () => {
  assert.ok((html.match(/<details class="faq-item">/g) ?? []).length >= 5, "faq entries");
  assert.ok((html.match(/runs-on: labic-/g) ?? []).length >= 1, "runner label example");
  const bytes = Buffer.byteLength(html, "utf8");
  assert.ok(bytes <= 120 * 1024, `index.html is ${bytes} bytes`);
  assert.ok(existsSync(join(root, "COPY.md")), "copy deck is required");
});

test("pricing buttons all point at the contact channel", () => {
  const start = html.indexOf('id="pricing"');
  const end = html.indexOf('id="faq"');
  assert.ok(start > 0 && end > start, "pricing section is missing");
  const hrefs = [...html.slice(start, end).matchAll(/href="([^"]+)"/g)].map((m) => m[1]);
  assert.equal(hrefs.length, 3, "expected one link per plan");
  for (const href of hrefs) assert.equal(href, "https://t.me/nsgo_dev");
});

test("project is named nsgo-labic and hosts under nsgo-dev", () => {
  assert.doesNotMatch(html, /fabic/i);
  assert.doesNotMatch(html, /fdaio/i);
  assert.match(html, /nsgo-dev\/nsgo-labic/);
  assert.match(html, /Labic/);
  const pkg = JSON.parse(readFileSync(join(root, "package.json"), "utf8"));
  assert.equal(pkg.name, "nsgo-labic");
  assert.equal(pkg.license, "Apache-2.0");
  assert.match(readFileSync(join(root, "LICENSE"), "utf8"), /Apache License\s+Version 2\.0/);
});

// GitHub Pages runs every Markdown file it publishes through Liquid. One `{{` that Liquid cannot close, such as a Go template with braces in its text, fails the whole site's build.
test("published Markdown has no braces that stop the Pages build", () => {
  const config = readFileSync(join(root, "_config.yml"), "utf8");
  const excluded = [...config.matchAll(/^ {2}- (\S+)$/gm)].map((match) => match[1]);
  const files = execFileSync("git", ["ls-files", "-z", "--", "*.md"], { cwd: root, encoding: "utf8" }).split("\0").filter(Boolean);
  assert.ok(files.includes("README.md"), "git lists the Markdown files");
  for (const file of files) {
    if (file.startsWith(".") || excluded.some((path) => file === path || file.startsWith(`${path}/`))) continue;
    const text = readFileSync(join(root, file), "utf8");
    assert.doesNotMatch(text, /\{\{(?![^{}]*\}\})/, `${file} has a {{ that Liquid cannot close: exclude it in _config.yml`);
  }
});
