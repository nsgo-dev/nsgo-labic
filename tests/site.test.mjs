import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const html = readFileSync(join(root, "index.html"), "utf8");

const metaContent = (attr, name) => {
  const pattern = new RegExp(`<meta\\s+${attr}="${name}"\\s+content="([^"]*)"`, "i");
  const match = html.match(pattern);
  return match ? match[1] : null;
};

test("document is a well-formed English page", () => {
  assert.match(html, /^<!doctype html>/i);
  assert.match(html, /<html lang="en">/);
  assert.match(html, /<meta charset="utf-8">/);
  assert.match(html, /name="viewport" content="width=device-width, initial-scale=1"/);
});

test("title and description meet search and share limits", () => {
  const title = html.match(/<title>([^<]+)<\/title>/);
  assert.ok(title, "title is required");
  assert.ok(title[1].trim().length <= 60, "title is too long");
  const description = metaContent("name", "description");
  assert.ok(description, "meta description is required");
  assert.ok(description.length >= 70 && description.length <= 160, "description length");
});

test("page has exactly one h1", () => {
  const h1 = html.match(/<h1[\s>]/g) ?? [];
  assert.equal(h1.length, 1);
});

test("social preview tags are complete", () => {
  assert.ok(metaContent("property", "og:title"));
  assert.ok(metaContent("property", "og:description"));
  assert.ok(metaContent("property", "og:image"));
  assert.match(metaContent("property", "og:url") ?? "", /^https:\/\//);
  assert.equal(metaContent("name", "twitter:card"), "summary_large_image");
  assert.match(html.match(/<link rel="canonical" href="([^"]+)"/)?.[1] ?? "", /^https:\/\//);
});

test("competitor is never mentioned", () => {
  assert.doesNotMatch(html, /cirun/i);
});

test("page stays inside the size budget", () => {
  const bytes = Buffer.byteLength(html, "utf8");
  assert.ok(bytes <= 120 * 1024, `index.html is ${bytes} bytes`);
});
