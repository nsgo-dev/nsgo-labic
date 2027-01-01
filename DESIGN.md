# NSGo Cloud design system

The console is a tool that people keep open all day: dense lists, hairlines instead of boxes, small crisp type, one color that means something, and the tiles of the systems as the only decoration. The values below are the ones in `internal/server/static/app.css`. When they differ, the CSS is right and this file must be corrected.

Paths in this file are relative to `internal/server`.

## Principles

1. **Blue signals action.** The accent marks what a person can do next and what is moving now: the primary button, the current page, a running build, reserved credits, focus. It never decorates a panel, a heading or a chart. The one exception is the cloud on the sign-in page, on a new account's first page and on the public first page.
2. **Loudness follows need.** What went well is quiet: a thin ring and a gray word. What needs a person is loud: a filled glyph and a colored word. One failure in a page of good builds is found without reading.
3. **The systems are the character.** Every target has the tile of its system, with a fixed color and outline: the Android robot, the four panes, the penguin, the globe and the outlines of the devices. Tiles are never tinted by a state, so a column of them is read by its shapes.
4. **A commit is one thing.** Its tag or branch is the headline, and its builds belong together. The list writes the commit once with its targets beside it, a build's page has its siblings as tabs, and a finished one has the packages of all of them.
5. **Hairlines, then space, then a box.** Separate with a line first. A box with a border is only for something that is one object: the composer, a package, a failure, a log, the summary of an order.
6. **The answer comes first.** A failed build opens on its error, a finished one on its download. Facts come beside it, never above it.
7. **Text only where it adds information.** No sentence repeats its heading, explains a control that is clear, or describes the page. A page has a title and no introduction.

## Color

Every color is a token that holds both themes with `light-dark()`. The page follows the system until the person chooses a theme, which sets `data-theme` on `<html>`. Colors stand only in the token block at the top of `app.css` and in the drawings of `icons.svg`; a test fails when another rule has one.

| Token | Light | Dark | Use |
|---|---|---|---|
| `--canvas` | `#ffffff` | `#0b0b12` | Page |
| `--rail` | `#f9f9fb` | `#0f0f18` | Side bar, top bar on phones |
| `--raised` | `#ffffff` | `#171722` | Menus, dialogs |
| `--sunken` | `#f7f7fa` | `#101019` | Log, proof rows of a package |
| `--hover` | `#f4f4f8` | `#14141f` | Row or quiet control under the pointer |
| `--pressed` | `#ebebf2` | `#1d1d2b` | Current page, selected filter, track of a segmented control |
| `--thumb` | `#ffffff` | `#34344a` | Chosen part of a segmented control |
| `--line` | `#e8e8ef` | `#1e1e2b` | Hairline between rows |
| `--line-strong` | `#d5d5e0` | `#2e2e40` | Hairline between groups and sections, borders of boxes and buttons, track of a meter |
| `--control` | `#8e8ea1` | `#646479` | Border of inputs, checkboxes and switches (3:1) |
| `--ink` | `#13131c` | `#eeeef4` | Text |
| `--ink-2` | `#50505f` | `#aaaabb` | Secondary text, labels |
| `--ink-3` | `#676777` | `#8b8b9e` | Tertiary text, idle icons. The lightest gray that may carry text |
| `--accent` | `#0067d8` | `#64b5ff` | Fill of the primary button, checked controls, focus ring |
| `--accent-hover` | `#005bbb` | `#8acaff` | The same under the pointer |
| `--on-accent` | `#ffffff` | `#0b0b12` | Text on the accent |
| `--accent-ink` | `#005cbe` | `#85c5ff` | Links, running builds, icon of the current page |
| `--accent-soft` | `#ebf5ff` | `#0d243b` | Checked tag, current plan, letter tile |
| `--accent-line` | `#b0d5ff` | `#254e78` | Border of the same |
| `--good` | `#17774a` | `#4cc38a` | Glyph of a success, shield of a signed package |
| `--bad` | `#c62839` | `#ff7480` | Failure, refusal, deletion |
| `--bad-soft`, `--bad-line` | `#fdf0f1`, `#f2c9ce` | `#241218`, `#56232c` | Failure panel, first error line, refused form |
| `--warn` | `#925600` | `#e8ab4f` | A fault of the service, a credential that is missing or expires soon |
| `--warn-soft`, `--warn-line` | `#fdf6e9`, `#eed7ab` | `#211a0e`, `#4d3b18` | Notes |
| `--mark` | `#007aff` | `#57b1ff` | NSGo ring and speed lines |
| `--tile-*` | | | Fill and drawing of each system's tile. Only those of the Apple systems change with the theme |
| `--scene-*` | | | The cloud with the hanging tiles |

The console and phone app share the same blue accent. Light mode pairs a deep blue button with white text. Dark mode pairs a lighter blue button with near-black text. The phone's sign-in and pairing actions keep the deeper blue under the white labels of iOS glass buttons in both appearances.

All text pairs reach 4.5:1 in both themes, `--ink-3` on `--hover` included. Check a new pair before using it; `contrastPairs` in `design_test.go` holds the list, and the test computes them.

## Type

Geist for everything, Geist Mono for what a machine wrote: commit ids, file names, checksums, log lines, variable names. Both are variable fonts under the SIL Open Font License, served from `/static`. Chinese and Japanese use the system's font, without tracking in headings.

| Role | Size / line | Weight | Tracking |
|---|---|---|---|
| Headline of the public first page | 48 / 52, phone 36 / 40 | 600 | -0.045em |
| Display (sign-in, first page, public pages) | 34 / 40, phone 30 / 35 | 600 | -0.04em |
| Title (`h1`) | 22 / 28 | 600 | -0.022em |
| Headline of a commit in the list | 16 / 22, phone 17 / 24 | 600 | -0.015em |
| Section (`h2`) | 15 / 20 | 600 | -0.01em |
| Body, lists, controls | 14 / 20 | 400, 450, 500 | 0 |
| Label, column head, hint | 13 / 16 to 18 | 400, 500 | 0 |
| Tag | 12 | 500 | 0 |
| Mono | 12 / 20, 14 / 24 for the first error | 400, 500 | -0.01em |

- Sentence case everywhere. No capitals, no letter-spaced labels.
- 600 is the heaviest weight. In a row, the name is 500 and the rest is 400.
- Prices of plans are 26 or larger.
- Numbers are tabular and align right in tables. Durations are `58s`, `2m 04s`, `1h 02m`.
- Inputs are 16px on phones, so that the browser does not zoom.

## Space and shape

- Steps: 4, 8, 12, 16, 20, 26, 32, 40, 56. The gutter is 32 and 16 on phones. Content is at most 1168 wide.
- Controls: 34 high, small 28, inputs 36. On phones 42, 36 and 44.
- Rows: 44 in tables, 52 in the grid of targets.
- Radii: 4 for tags, 6 for controls and rows, 10 for boxes and menus. Avatars, switches and the tiles of Android and the web are round.
- Only menus and dialogs have a shadow. In the dark theme, height is shown by a lighter surface and a stronger line.

## Icons and tiles

`static/icons.svg` holds all symbols. Those of actions and things are from Lucide (ISC), stroke 1.75, 16px, 14px inside small controls. `p-android`, `p-linux` and `github` are from Simple Icons (CC0), and `p-windows`, the states (`s-*`) and the mark are our own. `static/LICENSES.txt` names all of them and the fonts. An icon stands beside a word, or its control has an accessible name.

A template links a script, a style sheet or a drawing with `{{static "ui.js"}}`. The address changes with the content, so nobody sees a new page with an old script.

| Tile | Shape | Drawing |
|---|---|---|
| Android | Circle, green | Robot |
| Windows | Nearly square, blue | Four panes |
| Linux | Rounded, yellow | Penguin |
| Web | Circle, coral | Globe |
| macOS, iOS, tvOS, watchOS | Rounded, ink on light and light on dark | Outline of the device |

Sizes: 20 (`s`) in dense rows, 24 (`m`) in lists and tabs, 32 (`l`) in New build, Triggers and Signing, 40 (`xl`) beside the title of a build.

Use the NSGo ring and three speed lines (`#cloud-mark`) in the navigation bar and cloud illustration. The Cloud tile (`#mark`) places the white ring and pale blue lines on a sky-blue gradient. Leave the launcher tile square for the system mask.

## States of a build

Seven glyphs on a 16px grid. They differ in shape, so nobody needs the color, and the word always follows, visibly or for screen readers.

| State | Glyph | Color | Word |
|---|---|---|---|
| Queued | Dashed ring | `--ink-3` | gray |
| Launching | Ring with a quarter filled | `--accent-ink` | accent, 500 |
| Running | Turning arc around a dot | `--accent-ink` | accent, 500 |
| Succeeded | Thin ring with a check | `--good` | gray |
| Failed | Filled disc with a cross | `--bad` | red, 500 |
| Cancelled | Ring with a slash | `--ink-3` | gray |
| Error | Triangle with an exclamation mark | `--warn` | amber, 500 |

Failed is the fault of the build, error that of the service. Steps that a person takes have numbers, never one of these glyphs, which would look as if something were loading. The arc stands still when the person prefers reduced motion.

## How a page is made

A page is one template, `templates/<name>.html`, that defines `content` and starts with `<div class="head"><h1>…</h1></div>`. `pages.go` lists it in `consolePages` with its title and the style sheets it needs besides `app.css`, and its handler calls `s.render(w, r, name, pageData{…})`. `layout.html` puts the shell around it.

| Style sheet | Pages |
|---|---|
| `app.css` | The tokens, the shell and every part in this file |
| `builds.css` | Builds, build, new build, first visit |
| `manage.css` | Triggers, signing |
| `account.css` | Workspace, repositories, billing, account, devices, and the pages of one question: sign-in, authorization, pairing, terms, farewell and errors |
| `operator.css` | The runner service: overview, agents, new agent, runners, queue, jobs, job (with `builds.css`), groups, cloud, events |
| `site.css` | The public pages: first page, prices, docs |

Rules that only one area needs go into the sheet of that area. A part that two areas need moves to `app.css` and into this file.

A page with `alone: true` in `consolePages` has no side bar even for people who are signed in. The terms are one: until someone accepts them, the rest of the console is closed.

### Languages

Pages and messages by email are in English, Simplified Chinese and Japanese. The pages of operators, build logs and the command line tool are English.

- The English text is the key: `{{t "Delete {name}" .Name}}` in a template, `lang.T("Delete {name}", name)` in code. The values stand in the order of the English text. `internal/i18n/locales/*.yaml` has the other languages, and a text without a translation stays English.
- What is stored or sent in English, such as the reason of a build, the answer to a form or a message by email, is translated when it is shown. Its key is under `patterns`, which are also found by a text that has its values already. Keep a pattern out that could match what a person wrote.
- `{n}` is a number, and a value with `!`, such as `{reason!}`, is translated itself.
- A text with markup goes through `rich`, which escapes its values. A link in it is `<a{link}>` with `(link "/address")`.
- Write whole sentences, never parts that code joins: their order differs between languages. Between two sentences of a template stands `{{gap}}`.
- The language is the one of the address, then the one chosen in the menu, then the browser's. The first page, the prices, the docs and the legal pages have an address in every language, such as `/ja/pricing`; the others have one address.
- The docs are in `docs/cloud`, with a directory for each other language. A translation has the headings, links and code of the English page, whose anchors it takes.
- Tests fail for a text without a translation and for a translation that nothing says. `LABIC_PAGES_LANG=ja` captures the pages in a language.

### What templates can call

| Call | Gives |
|---|---|
| `{{t "Open {name}" .Name}}`, `{{rich "<b>{n}</b> left" .N}}` | A text in the language of the page, without and with markup |
| `{{icon "tag"}}`, `{{icon "x" "s14"}}` | A symbol, with classes. Hidden from screen readers |
| `{{tile "windows_x64" "m"}}` | The tile of a system or of a target's system. Hidden from screen readers |
| `{{state .Status}}` | The glyph and the word of a state |
| `{{glyph .Status}}`, `{{word .Status}}` | Only the glyph, with the word for screen readers, or only the word |
| `{{day .At}}`, `{{date .At}}`, `{{clock .At}}`, `{{moment .At}}` | `<time>` as 2 Jan 2006, 2 January 2006, 15:04, or 2 Jan 2006, 15:04 UTC. They take a time or a pointer, and give nothing for nil |
| `{{took .Duration}}` | 2m 04s |
| `{{count .N "build" "builds"}}`, `{{commas .N}}` | 3 builds, 1,486 |
| `{{size .Bytes}}`, `{{target .ID}}`, `{{short .SHA}}` | 38.2 MB, Windows x64, 9c41e07 |
| `{{template "x" (args "Grid" .Grid "Rates" true)}}` | Several values for one part |

### Parts in `templates/parts.html`

| Part | Takes | Shows |
|---|---|---|
| `notices` | The page | Paused service, suspended workspace, a team without a plan, failed payment, paused signing and invitations. The shell puts them above every page they matter to |
| `refusal` | `formState` | Why a form was refused, above it |
| `field-error` | `formState` | The same for one field, directly under it |
| `targets` | `args "Grid" targetGrid "Rates" bool` | The grid of targets |
| `log-lines` | A list of `logLine` | The numbered lines of a log, inside of `<ol class="log">` |
| `pager` | `pagerView` | The way through a list with numbered pages |
| `scene` | Nothing | The cloud with the tiles hanging from it |

### What the shell gives every page

`.Shell` is a `shellView`: the selected `Workspace` with its rights, `Workspaces`, `Plan`, `PastDue`, `Invitations`, `Credits` and `Operator`. `.Shell.CanBuild` and `.Shell.CanManage` say what the person may do in the workspace. Leave out what a person may not do instead of disabling it.

### Views

Handlers fill one view struct for each page from what the server knows. A template never computes, and a page shows nothing that no view has.

| Page | View | File |
|---|---|---|
| Builds | `buildsView`: `Commits` with their `buildRow`s, `Composer`, `List` with the filters, `First` | `build_list.go` |
| New build | `newBuildView`: `Repos`, `Grid`, `MaxMinutes`, `Commit` for more targets of a commit | `new_build.go` |
| Build | `buildView`: `Commit`, `Steps`, `Siblings`, `Packages`, `Files`, `More`, `Log`, `Newer`, `Extend` | `build_page.go`, `build_log_view.go` |
| Triggers | `triggersView`: `Rows` with the targets of a pattern together, `Grid`, `Refused` with the targets of a push together | `triggers_page.go` |
| Signing | `signingView`: `Repository` with `Systems` for the coverage, `Groups` with what is `Stored`, `Missing` and can be added, `Values` and `Refs` | `signing_page.go` |
| Workspace | `workspaceView`: `Current` with the role and the plan, `Members`, `Invitations`, `Sources` for private code, `Hosts` with the token of a new one, `Events` | `workspaces.go` |
| Repositories | `repositoriesView`: `Rows` with the repositories of the person and those of the workspace together | `repositories_page.go` |
| Billing | `billingView`: `Gauges` for the month, `Plans` side by side with the same `Rows`, which `planRows` in `site.go` also gives the page of prices, `Entries` of the prepaid credits | `billing.go` |
| Account | `accountView`: `Email`, `Accepted`, `Needs` with the teams that block a deletion | `exit_handlers.go` |

The kind of a credential is also the end of the id of the form that adds it: `#add-<kind>`. A link to it opens the form.

### Refused forms

A refused form is shown again on the page it is on, with what was typed. The page's view has a `Form`, whose `ID` names the form that was refused.

```html
{{with $form.Above "trigger" "pattern"}}{{template "refusal" .}}{{end}}
<label class="field"><span>Name or pattern</span>
<input name="pattern" value="{{$form.Value "trigger" "pattern" "v*"}}" {{$form.Invalid "trigger" "pattern"}}>
{{with $form.At "trigger" "pattern"}}{{template "field-error" .}}{{end}}</label>
```

`Above` takes the names of the fields that show their refusal themselves with `At`, and gives only what none of them shows. `Value` has the fallback for a form that was not refused. `Has` is for fields with several values.

## Components

**Button** (`.btn`). Default: canvas, `--line-strong` border. `primary`: accent fill, at most one in a view. `plain`: no border, for secondary actions and for actions in rows. `danger`: red text, and a soft red fill only under the pointer. `small` in rows and section heads, `big` on the first page, `wide` for the width of its box. New build in the side bar is a default button, because the page beside it has the filled one.

**Focus**. A 2px accent outline, 2px outside. Inputs draw it on their border. Never remove it.

**Field** (`.field`). The label is above, 13px, 500. Fields stand on a grid (`.form-row`, with `.form-3` for three), never in a line that wraps by itself. `.inline` is for one field with its button. A `.hint` is only for a limit or a costly mistake.

**Refusal**. `field-error` under the field, or `.note.bad` above the form when no field is to blame. Both have `role="alert"` and the link that solves it.

**Segmented control** (`.seg`). Radio buttons for two or three choices that all fit in a row. `long` puts them below each other on phones. More choices take a select.

**Tick** (`.tick`). A checkbox that reads as a tag. Checked: soft accent fill, accent line, filled box with a check.

**Grid of targets** (`.matrix`, part `targets`). One row for each system with its tile, its architectures as ticks, and its rate at the right. A row that the workspace cannot build says why in its place, with the link that changes it.

**Check** (`.check`). A checkbox with a sentence, such as the acceptance of terms, above the button that needs it.

**Switch** (`.toggle`). For something that is active or paused. It is the submit button of its own form, with `role="switch"` and `aria-checked`.

**Small select** (`.pick`). A filter, or a value in a table that can be changed. The form of a filter has `data-auto` and applies at once. The form of a value has `data-save`, and its button appears when another value is chosen: arrow keys change a closed select on the way to the wanted one, so a change must not be stored by itself.

**Quick build** (`.composer`). Repository, ref and targets have persistent labels. The action shows the number of builds and the maximum reservation. More options posts the draft to the new build page without starting it. On phones Quick build expands above the filters and stays open after a refusal.

**New build** (`.order`). The selected targets and their rates sit next to the form. At 1080px and below the action and maximum reservation stay at the bottom of the viewport while the form scrolls.

**List of builds** (`.builds`). A table with a `tbody` for each commit, whose first cells span its rows. The commit is its tag or branch as a headline, with the repository and the short commit small beneath it. Lines between builds of one commit start at the target, those between commits go from edge to edge. Columns: commit, target with number and shield, state, duration, credits, start. A shield says that packages are signed, and words appear only when credentials are missing. A running build has its time so far, a queued one its place in the queue.

**Filters** (`.bar`). States are links with their glyphs, Failed first. Repository and target are selects at the right. On phones the state is a select too. Clear filters removes all three filters together.

**Tabs** (`.tabs`). The siblings of a build (`.mates`, with tile, state and duration, and a soft red ground on the ones that failed), or the sections of a page, which stand below each other and are links to their ids. A 2px accent line under the current one. On phones they scroll sideways, fade at the edges, and start with the current one in view.

**Stops** (`.stops`). Queued, machine, building and packages with their times, in one slim row. On a failed build they are among the facts.

**Failure** (`.failure`). The reason as the head, then the log from the first error, with the lines before it folded. Only the first error is red, because it is the one to fix. A button copies the error.

**Log** (`.log` in `.logbox`). An ordered list, mono, lines numbered and linked, long lines wrapped under themselves. It never scrolls sideways. That of a good build is folded.

**Package** (`.pkg`). Tile, name, size and a button to download, then the proof: signer, certificate and checksum, each with a button to copy. Files that accompany a package are rows below it with their own download. Only the first package has the primary button.

**Facts** (`.sheet`). Term left in `--ink-3`, value right, hairlines between. In `.cols` they stand 264 wide beside the content, below it under 1080. A row of short facts under a title is `.facts`.

**Meter** (`.meter`). 4px, as an SVG whose widths are attributes, because the content security policy forbids `style`. Used credits in `--ink-2`, reserved ones in the accent.

**Menu** (`details.menu` with `.pop` and `.pop-item`). Opens without a script. With one, a click elsewhere or Escape closes it and returns the focus.

**Dialog** (`.dialog`). A question before something that cannot be undone. It is a popover: `<button popovertarget="id">` opens it without a script. What only the owner of a workspace can lose asks for its name on a page of its own.

**Tables** (`.t`). 44 high, column heads 13px in `--ink-3`, no zebra, no outer border. Actions at the right are plain buttons that name their object for screen readers. On phones each row becomes a block: `.prime` and `.act` make its first line, `.sub` is gray, `.brk` takes a line, and `data-label` puts the name of its column before a value. `.wide-t` in `.scroll` stays a table and scrolls.

**Band** (`.band`). A row of a page with settings: its name at the left, with the tile of its system, and what belongs to it on one axis at 244, the same as in the lists of builds and triggers. Under 1240 wide the axis is at 176, on phones the name is above.

**Coverage** (`.cover`). What a repository can sign: a cell for each system with its tile and Ready, or what it needs as a link to the form that adds it. Without a branch or tag that may sign, credentials sign nothing, so the cell says that instead of Ready. Under 1240 wide it is a list.

**Credentials** (`.creds`). A row for each stored one with what it signs, until when, and a button to delete it, which asks first. What is missing stands in the same list with a button to add it. One that expires soon or has expired says so and has a button to replace it.

**Opener** (`details.opener`, `details.adder`). A button that becomes the title of its form, in the place where the result will be. The form is open when it was refused, and when the page has nothing else yet.

**Settings** (`.sets` with `.set`). The name of a setting at the left on an axis of 252, what changes it at the right, hairlines between. On phones the name is above and buttons take the width.

**Terms** (`.terms`). What something means or does, term left and sentence right: the roles, and what a deletion removes at once, later and never.

**Gauges** (`.gauges`). The usage of the month in one band: label, number with its limit, meter and when it starts again. A full one says in red what no longer works. Under 1080 they stand two by two.

**Plans** (`.plans`). Columns without boxes that share one list of names at the left, so a row is compared across. The plan of the workspace has the soft accent ground and its line on top. Under 1160 each plan is a box that names its own rows, the current one first.

**Pairing** (`.pairing`). The one filled panel of the console, because the QR code and the code to type are one object that is there for five minutes.

**Gate** (`.gate`). A page with one question: a tile, the title at 30, one sentence, one primary button. It stands without the side bar where nothing else is open. `.welcome` puts it beside the scene.

**Fold** (`details.fold`). Something long that few people need, such as the log of a good build.

**Notes** (`.note`). Amber for the state of the service, `bad` for what the person has to solve, `news` for an invitation. An action stands at the right.

**Needs action** (`.todo`). The amber list under the title of the overview and of the agents: what stands, what it causes, and the button that solves it. It is absent when there is nothing to do.

**Numbers** (`.stats`). A band of counts between two hairlines. Each is a link to the list it counts, and only a count of failures has a color.

**Machine** (`.unit`, part `agent-name`). The tile of its system, its name, and what it is made of as the small line. Its state is a glyph and a word from the states of a build: Busy runs, Online succeeded, Offline is cancelled, Not started is an error.

**Usage of a machine** (`.gauge`). Name, meter and value in one line. `agents.js` writes the values and widths again every 20 seconds, by `data-field` and `data-bar`.

**List by day** (`tbody.day`). Jobs and events have one head for each day, so their rows show only the time.

**Public pages** (`site.html`). A bar with the mark, the pages and Sign in, and the languages and the theme at the foot. Parts are separated by a line and start with an `h2` of 22. The cloud stands beside the headline of the first page and shows only systems that are offered. The prices are columns that share one list of names, and on phones a box for each plan. The docs have their pages at the left, 680 of text, and the parts of the page at the right; on phones the pages are tabs.

**Empty list** (`.empty`). One line and the action that fills the list, in the place of the list.

**Scene** (`.scene`). The filled cloud with the tiles hanging from it. Only on the sign-in page, a new account's first page and the public first page.

## Structure of the console

```
NSGo Cloud
[workspace]            switch, New team workspace
New build              /builds/new
Builds                 /builds, /builds/{id}
Triggers               /triggers: pushes that build, and pushes without a build
Signing                /signing: credentials, variables, refs that may sign, pause
---
Workspace              /workspace: members, private code, build hosts, audit log, settings
Repositories           /repositories: connect, refresh, pause, results on commits, remove
Billing                /billing: usage, prepaid credits, plans
---
credits of the month   leads to Billing
[account]              Account, Devices, Runner service, theme, language, Sign out
```

- **Workspace switch**: names the workspace on every page. Its menu is one form in which each workspace is a submit button, so it works without a script, and it returns to the page if the person may open it in the other workspace. From the page of a build or of a new build it leads to the builds of the other workspace. A link to a build opens it whichever workspace is selected, and the page names the one it belongs to.
- **Runner service**: operators find the pages for self-hosted runners in the menu of the account, only when jobs are enabled. They open in a side bar of their own, headed Runner service, with one link back to the builds, and no workspace or credits. Its pages are Overview, Agents, Runners, Queue, Jobs, Groups, Cloud, Events and Repositories. Nobody else sees that it exists. A server that has jobs and no builds opens there directly. Only these pages name the edition of the server.
- **Phones and small tablets** (under 960): a top bar with the mark, the workspace, the plus for a new build and the account, and under it the pages as a row of links. Nothing hides behind a menu button.
- **Old addresses**: `/builds#triggers`, `/builds#signing` and `/builds#new-build` lead to the pages that these parts became, and so do `/dashboard#groups` and `/dashboard#audit`.

| Page | First thing | Then |
|---|---|---|
| Builds | Composer | Filters, list by commit |
| New build | Source, targets, package and signing | Summary with rates and what will be reserved |
| Failed build | Reason and error | Facts, the rest of the log |
| Finished build | Package to download | Other files, packages of the other targets, log, facts |
| Open build | State, stops, and why it waits | Log that follows, facts, Cancel build |
| Triggers | List of triggers. The cross at a target and the bin at a trigger ask first | New trigger, which opens in place with the grid of targets, then pushes without a build |
| Signing | One repository: what it can sign, and which branches and tags may | Its credentials with what is missing, each added in place, then variables and files |
| Billing | Usage of the month | Prepaid credits, then plans. The free plan and a team without one have the plans first |
| Workspace | Members and invitations | Private code, build hosts, settings with export and deletion, audit log |
| Repositories | One table: repository, results on commits, switch, removal | Refresh and Connect in the head |
| Account | Email and choices | Accepted terms, deletion |
| First page | The step to take now. A team without a plan starts with choosing one, or with whom to ask | Next steps, what the plan includes |
| Overview of the runner service | What needs an action | Counts, agents, queue, latest jobs |
| Agents, Runners | Counts with filters | The table |
| Queue | Pools with what they wait for | Pending jobs, oldest first |
| Jobs | Queued jobs that nothing here runs | Jobs by day |
| Job | State, or the failure | Log, facts, ledger |
| Cloud | Accounts and their machines | New machine, own machines |

## Rules of the page

- The content security policy is `default-src 'self'; style-src 'self'`: no `style` attributes, no inline scripts or styles, no other hosts. Widths that depend on data are attributes of an SVG.
- Every form works without a script. What a script adds is written neutrally by the server and replaced: "targets" becomes "3 targets".
- Times are UTC and say so once, in the head of the column or beside the value.
- Motion: 120 ms for color, 150 ms for a chevron, and the arc of a running build. None with reduced motion.
- Widths: 360 to 1600. Under 1256 the list of builds drops credits and numbers. Under 1080 facts go below the content. Under 960 the side bar becomes the top bar and tables become blocks.
- A column of the list that has no room keeps its cells and gets no width. Without them, the heads that span all columns would make one of their own.

### Scripts

`theme.js` and `shell.js` run in the head, before the first paint. `ui.js` sends each form once and shows a ring in its button until the next page is there. The rest works from attributes:

| Attribute | Effect |
|---|---|
| `data-copy`, `data-copy-from` | A hidden button appears, and copies the value or the text of the element with that id. Its word is in a `<span>` |
| `data-auto` on a form that filters | Submits when a value changes, and hides the button |
| `data-save` on a form that changes something | Shows the button only while the value is not the stored one |
| `data-seconds` | Goes on counting a running time |
| `data-wait` on a button | Turns it off for that many seconds and counts them down |
| `data-branch-of` on a select | Proposes the default branch of the chosen repository in the input with that id |
| `data-minutes` on a form with targets | Updates the selection, action and reservation from the checked targets, their `data-rate` and the chosen host pool. Build forms also check host and store compatibility before submitting |

## Do

- Put the commit once and its targets beside it.
- Let a finished, healthy page be calm, with the tiles as its color.
- Give an empty list one line and the action that fills it.
- Align everything to the left edge of the title. Numbers and actions align to the right edge.

## Don't

- No cards in cards, no gray panels on a gray page, no colored left borders, except the mark of the first error in a log.
- No second accent, no gradient, no colored icons except the tiles.
- No pills for states: a glyph and a word are enough.
- No introduction under a title, and no text that says what the layout shows.
- No icon without a word or an accessible name, no emoji, no exclamation marks.
- No number that the server does not know.

## Looking at the pages

`TestCapturePages` writes every page of the console, in the states that matter, to a directory without starting a server:

```sh
LABIC_PAGES_DIR=/absolute/directory go test -count=1 -run '^TestCapturePages$' ./internal/server
```

The files refer to `/static/`, which has to be `internal/server/static` when they are rendered. Look at each changed page in light, dark and 390 wide, and at 360 and 1600 when its layout changed.
