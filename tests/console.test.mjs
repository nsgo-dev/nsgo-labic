import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { launch, serve } from "./cdp.mjs";

test("build forms keep choices, prices and validation in sync", async (t) => {
  const root = fileURLToPath(new URL("../", import.meta.url));
  const pages = mkdtempSync(join(tmpdir(), "labic-pages-"));
  t.after(() => rmSync(pages, { recursive: true, force: true }));
  execFileSync("go", ["test", "-count=1", "-run", "^TestCapturePages$", "./internal/server"], {
    cwd: root, env: { ...process.env, LABIC_PAGES_DIR: pages },
  });
  symlinkSync(join(root, "internal/server/static"), join(pages, "static"), "dir");
  const server = await serve(pages);
  t.after(server.close);
  const browser = await launch();
  t.after(browser.close);
  const { evaluate, navigate, resize } = browser;
  const click = (selector) => evaluate(`document.querySelector('${selector}').click()`);
  const visible = (selector) => evaluate(`document.querySelector('${selector}').getClientRects().length > 0`);
  for (const width of [360, 390, 960, 1081, 1440, 1600]) {
    await resize(width, 844);
    await navigate(server.url + "/builds.html");
    if (width <= 960) {
      assert.equal(await visible(".composer"), false);
      await click(".quick-toggle");
    }
    assert.ok(await visible(".composer"));
    await click(".composer summary");
    await click("[data-clear]");
    await click(".composer .primary");
    assert.ok(await visible("[data-target-error]"));
    assert.equal(await evaluate("document.activeElement.hasAttribute('data-target-error')"), true);
    await click('input[value="web"]');
    await click('input[value="linux_x64"]');
    assert.equal(await visible("[data-target-error]"), false);
    await click("[data-done]");
    assert.equal(await evaluate("document.activeElement.tagName"), "SUMMARY");
    assert.equal(await evaluate("document.querySelector('[data-start]').textContent"), "Start 2 builds");
    assert.equal(await evaluate("document.querySelector('[data-reserved]').textContent"), "120");
    assert.ok(await evaluate("document.documentElement.scrollWidth <= innerWidth"));

    await navigate(server.url + "/builds-new.html");
    await click("[data-clear]");
    await click('input[value="web"]');
    await click('input[name="channel"][value="store"]');
    assert.ok(await visible("[data-target-error]"));
    await click('input[name="channel"][value=""]');
    assert.equal(await visible("[data-target-error]"), false);
    assert.ok(await evaluate("document.documentElement.scrollWidth <= innerWidth"));
  }
  // A form goes out once, and its button says so. A code for an address needs a minute before the next one.
  await navigate(server.url + "/account-new.html");
  const sent = await evaluate(`(() => {
    const form = document.querySelector('form[action="/workspace/email"]');
    form.elements.address.value = "noor@example.com";
    const passed = [];
    addEventListener("submit", (event) => { passed.push(!event.defaultPrevented); event.preventDefault(); });
    const button = form.querySelector("button");
    for (const _ of [1, 2, 3]) form.requestSubmit(button);
    const busy = button.getAttribute("aria-busy");
    dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }));
    form.requestSubmit(button);
    return { passed, busy };
  })()`);
  assert.deepEqual(sent, { passed: [true, false, false, true], busy: "true" });
  const again = '[...document.querySelectorAll("[data-wait]")].map((button) => [button.disabled, button.textContent])';
  const page = readFileSync(join(pages, "account-code.html"), "utf8");
  assert.match(page, /data-wait="\d+"/);
  writeFileSync(join(pages, "account-wait.html"), page.replace(/data-wait="\d+"/, 'data-wait="1"'));
  await navigate(server.url + "/account-wait.html");
  assert.deepEqual(await evaluate(again), [[true, "Send again in 1 s"]]);
  for (let i = 0; i < 50 && (await evaluate(again))[0][0]; i++) await new Promise((done) => setTimeout(done, 100));
  assert.deepEqual(await evaluate(again), [[false, "Send code"]]);

  await resize(390, 844);
  await navigate(server.url + "/builds-refused.html");
  assert.ok(await visible(".composer"));
  assert.ok(await visible("#refused"));
  assert.deepEqual(browser.consoleErrors, []);
});

test("the console and phone share one Cloud tile, with the launcher mask left to the OS", () => {
  const asset = (path) => readFileSync(new URL("../" + path, import.meta.url), "utf8").trim();
  const tile = asset("internal/server/static/favicon.svg");
  const symbol = tile.replace('<svg xmlns="http://www.w3.org/2000/svg"', '<symbol id="mark" stroke="none"').replace("</svg>", "</symbol>");
  assert.ok(asset("internal/server/static/icons.svg").includes(symbol));
  assert.equal(asset("app/assets/mark.svg"), tile);
  assert.equal(asset("app/assets/Icon.svg"), tile.replace(' rx="230"', ""));
});
