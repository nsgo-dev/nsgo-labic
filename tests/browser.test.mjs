import { test } from "node:test";
import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";
import { launch, serve } from "./cdp.mjs";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");

test("page behaves at desktop and phone widths", { timeout: 90000 }, async () => {
  const server = await serve(root);
  let browser;
  try {
    browser = await launch();
    for (const viewport of [{ width: 1440, height: 900 }, { width: 390, height: 844 }]) {
      await browser.resize(viewport.width, viewport.height);
      browser.consoleErrors.length = 0;
      await browser.navigate(`${server.url}/index.html`);

      const layout = await browser.evaluate(`(() => {
        const notFitted = [...document.querySelectorAll('body *')]
          .filter((el) => {
            const rect = el.getBoundingClientRect();
            if (!rect.width || !rect.height) return false;
            if (el.closest('.logos-viewport, .term-body, .code')) return false;
            return rect.right > innerWidth + 1;
          })
          .map((el) => el.tagName.toLowerCase() + (el.className ? '.' + String(el.className).split(' ')[0] : ''))
          .slice(0, 5);
        return {
          innerWidth,
          scrollWidth: document.documentElement.scrollWidth,
          h1: document.querySelector('h1')?.getBoundingClientRect().width ?? 0,
          notFitted,
        };
      })()`);

      assert.equal(layout.scrollWidth, viewport.width, `${viewport.width}px: page scrolls sideways`);
      assert.deepEqual(layout.notFitted, [], `${viewport.width}px: elements exceed the viewport`);
      assert.ok(layout.h1 > 0, `${viewport.width}px: headline is not rendered`);

      const faq = await browser.evaluate(`(() => {
        const item = document.querySelector('.faq-item');
        const before = item.open;
        item.querySelector('summary').click();
        const after = item.open;
        item.querySelector('summary').click();
        return { before, after, closed: item.open };
      })()`);
      assert.equal(faq.before, false);
      assert.equal(faq.after, true, "faq item does not open");
      assert.equal(faq.closed, false, "faq item does not close");

      const fonts = browser.consoleErrors.filter((text) => !/fonts\.(googleapis|gstatic)\.com/.test(text));
      assert.deepEqual(fonts, [], `${viewport.width}px: console errors`);
    }

    await browser.resize(390, 844);
    await browser.navigate(`${server.url}/index.html`);
    const menu = await browser.evaluate(`(() => {
      const toggle = document.querySelector('.nav-toggle');
      const links = document.querySelector('.nav-links');
      const closedDisplay = getComputedStyle(links).display;
      toggle.click();
      const openedDisplay = getComputedStyle(links).display;
      const expanded = toggle.getAttribute('aria-expanded');
      document.querySelector('.nav-links a').click();
      return { closedDisplay, openedDisplay, expanded, afterClick: getComputedStyle(links).display };
    })()`);
    assert.equal(menu.closedDisplay, "none");
    assert.equal(menu.openedDisplay, "flex", "menu does not open");
    assert.equal(menu.expanded, "true");
    assert.equal(menu.afterClick, "none", "menu does not close after a link is used");

    const phoneMenu = await browser.evaluate(`getComputedStyle(document.querySelector('.nav-toggle')).display`);
    assert.notEqual(phoneMenu, "none", "menu toggle is hidden at phone width");

    await browser.resize(1440, 900);
    await browser.navigate(`${server.url}/index.html`);
    const desktopMenu = await browser.evaluate(`getComputedStyle(document.querySelector('.nav-toggle')).display`);
    assert.equal(desktopMenu, "none", "menu toggle shows at desktop width");
  } finally {
    await browser?.close();
    server.close();
  }
});
