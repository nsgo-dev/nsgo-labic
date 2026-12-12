// Builds the Artifact preview file from the deployable page.
// The published page is wrapped in a document skeleton, so the preview must not
// carry its own <html>, <head> or <body> tags.
import { readFileSync, writeFileSync, mkdirSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const source = readFileSync(join(root, "index.html"), "utf8");

const title = source.match(/<title>([\s\S]*?)<\/title>/)?.[1].trim() ?? "Page";
const search = source.match(/<meta name="claude:search" content="([^"]*)">/)?.[0] ?? "";
const fonts = [...source.matchAll(/<link[^>]+fonts\.(?:googleapis|gstatic)\.com[^>]*>/g)]
  .map((match) => match[0])
  .join("\n");
const style = source.match(/<style>([\s\S]*?)<\/style>/)?.[1] ?? "";
const body = source.match(/<body>([\s\S]*)<\/body>/)?.[1] ?? "";

const out = [
  `<title>${title}</title>`,
  search,
  fonts,
  `<style>${style}</style>`,
  body.trim(),
  "",
].join("\n");

mkdirSync(join(root, "preview"), { recursive: true });
writeFileSync(join(root, "preview/artifact.html"), out);
console.log(`wrote preview/artifact.html (${Buffer.byteLength(out)} bytes)`);
