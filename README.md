# nsgo-labic

Landing page for Labic CI runners: ephemeral GitHub Actions runners on public
clouds, private clouds, bare metal, and personal machines.

The page is one static file with inline CSS and JavaScript. There is no build
step and there are no npm dependencies. The tests use node's built-in test
runner and drive the local Chrome installation through the DevTools protocol.

## Commands

```bash
npm run serve    # http://localhost:4173
npm test         # structural checks, then browser checks at 1440px and 390px
npm run shoot    # re-render preview-desktop.png, preview-mobile.png, og.png
npm run preview  # build the artifact preview fragment in preview/
```

Set `CHROME_PATH` if Chrome is not at the default macOS location.

The structural checks read `index.html` as text. The browser checks serve the
repository over a local HTTP server, open it in headless Chrome, and measure the
layout, the FAQ accordion, and the phone menu. Font downloads from Google are
allowed to fail; the page falls back to system fonts.

## Files

| Path | Purpose |
|------|---------|
| `index.html` | The page |
| `assets/favicon.svg` | Tab icon |
| `og.html`, `og.png` | Social preview source and rendered image |
| `preview-desktop.png`, `preview-mobile.png` | Rendered previews |
| `COPY.md` | Copy deck and claim ledger |
| `tests/site.test.mjs` | Structural checks |
| `tests/browser.test.mjs` | Layout and interaction checks |
| `tests/cdp.mjs` | Minimal DevTools protocol client used by the browser checks |
| `scripts/shoot.mjs` | Preview renderer |
| `scripts/build-preview.mjs` | Builds the artifact preview fragment |
| `TASKS.md` | Task record |

## Accessibility

Contrast is measured with the WCAG relative luminance formula on the tokens in
`index.html`:

| Pair | Ratio |
|------|-------|
| `--fg` on `--bg` | 17.3:1 |
| `--fg-dim` on `--bg` | 9.7:1 |
| `--fg-dim` on `--surface` | 8.9:1 |
| `--fg-faint` on `--bg` | 6.0:1 |
| `--accent` on `--bg` | 7.4:1 |
| `--accent-ink` on `--accent` | 7.3:1 |

Every pair passes the 4.5:1 threshold for body text. The page has one `h1`,
headings step without gaps, each control has a visible focus ring, the FAQ uses
native `details` elements, and the phone menu is a button with `aria-expanded`.

## Deployment

The page needs a static host and nothing else. Serve `index.html`, `og.png` and
`assets/` from the same directory.

The repository publishes itself with GitHub Pages from the `main` branch root:

```text
https://nsgo-dev.github.io/nsgo-labic/
```

The canonical URL, `og:url` and `og:image` already point at that address. Add a
custom domain in the repository settings and a `CNAME` file if the site moves.

## License

Apache License 2.0. See `LICENSE`.
