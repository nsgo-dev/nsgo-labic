// Renders the preview images with Chrome through the DevTools protocol, so the
// viewport metrics match what the browser test measures.
import { writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";
import { launch, serve } from "../tests/cdp.mjs";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const server = await serve(root);
const browser = await launch();

const shots = [
  { file: "preview-desktop.png", page: "index.html", width: 1440, height: 900 },
  { file: "preview-mobile.png", page: "index.html", width: 390, height: 844 },
  { file: "og.png", page: "og.html", width: 1200, height: 630 },
];

try {
  for (const shot of shots) {
    await browser.resize(shot.width, shot.height);
    await browser.navigate(`${server.url}/${shot.page}?shot=${shot.width}`);
    const { data } = await browser.connection.send("Page.captureScreenshot", {
      format: "png",
      captureBeyondViewport: false,
    }, browser.sessionId);
    writeFileSync(join(root, shot.file), Buffer.from(data, "base64"));
    console.log(`${shot.file} ${shot.width}x${shot.height}`);
  }
} finally {
  await browser.close();
  server.close();
}
