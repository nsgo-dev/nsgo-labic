# fabic-site

Landing page for Fabic CI runners: ephemeral GitHub Actions runners on public
clouds, private clouds, bare metal, and personal machines.

The page is one static file with inline CSS and JavaScript. There is no build
step and there are no npm dependencies.

## Commands

```bash
npm run serve   # http://localhost:4173
npm test        # structural and browser checks
```

The browser checks drive the local Chrome installation through the DevTools
protocol. Set `CHROME_PATH` if Chrome is not at the default macOS location.

## Files

| Path | Purpose |
|------|---------|
| `index.html` | The page |
| `assets/favicon.svg` | Tab icon |
| `og.html`, `og.png` | Social preview source and rendered image |
| `preview-desktop.png`, `preview-mobile.png` | Rendered previews |
| `COPY.md` | Copy deck and claim ledger |
| `TASKS.md` | Task record |

## Regenerating images

```bash
CHROME="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
"$CHROME" --headless --disable-gpu --hide-scrollbars \
  --window-size=1200,630 --screenshot=og.png file://"$PWD/og.html"
"$CHROME" --headless --disable-gpu --hide-scrollbars \
  --window-size=1440,900 --screenshot=preview-desktop.png file://"$PWD/index.html"
"$CHROME" --headless --disable-gpu --hide-scrollbars \
  --window-size=390,844 --screenshot=preview-mobile.png file://"$PWD/index.html"
```
