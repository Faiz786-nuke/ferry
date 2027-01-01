---
version: alpha
name: Ferry
description: The dashboard of Ferry, which moves live services to Go or Rust.
colors:
  primary: "#1F883D"
  primary-hover: "#1C8139"
  on-primary: "#FFFFFF"
  background: "#FFFFFF"
  surface: "#FFFFFF"
  inset: "#F6F8FA"
  raised: "#F6F8FA"
  overlay: "#FFFFFF"
  button: "#F6F8FA"
  button-hover: "#EFF2F5"
  on-surface: "#1F2328"
  muted: "#59636E"
  line: "#D1D9E0"
  control: "#818B98"
  old: "#BC4C00"
  new: "#0969DA"
  good: "#1A7F37"
  good-surface: "#DAFBE1"
  warn: "#9A6700"
  warn-surface: "#FFF8C5"
  error: "#D1242F"
  error-surface: "#FFEBE9"
  danger: "#CF222E"
  focus: "#0969DA"
  code-keyword: "#CF222E"
  code-text: "#0A3069"
  code-number: "#0550AE"
  code-call: "#6639BA"
  dark:
    primary: "#238636"
    primary-hover: "#1F7A32"
    on-primary: "#FFFFFF"
    background: "#0D1117"
    surface: "#0D1117"
    inset: "#010409"
    raised: "#151B23"
    overlay: "#151B23"
    button: "#212830"
    button-hover: "#262C36"
    on-surface: "#F0F6FC"
    muted: "#9198A1"
    line: "#3D444D"
    control: "#656C76"
    old: "#DB6D28"
    new: "#4493F8"
    good: "#3FB950"
    good-surface: "#12261E"
    warn: "#D29922"
    warn-surface: "#272215"
    error: "#FA5E55"
    error-surface: "#24171C"
    danger: "#B62324"
    focus: "#1F6FEB"
    code-keyword: "#FF7B72"
    code-text: "#A5D6FF"
    code-number: "#79C0FF"
    code-call: "#D2A8FF"
typography:
  display:
    fontFamily: Mona Sans
    fontSize: 3.5rem
    fontWeight: 600
    lineHeight: 1.06
    letterSpacing: -0.03em
    fontVariation: '"wdth" 112'
  headline-lg:
    fontFamily: Mona Sans
    fontSize: 1.25rem
    fontWeight: 600
    lineHeight: 1.3
  headline-md:
    fontFamily: Mona Sans
    fontSize: 0.875rem
    fontWeight: 600
    lineHeight: 1.45
  figure:
    fontFamily: Mona Sans
    fontSize: 1.125rem
    fontWeight: 600
    lineHeight: 1.5
  body-md:
    fontFamily: Mona Sans
    fontSize: 0.875rem
    fontWeight: 400
    lineHeight: 1.5
  label-md:
    fontFamily: Mona Sans
    fontSize: 0.875rem
    fontWeight: 500
    lineHeight: 1.45
  body-sm:
    fontFamily: Mona Sans
    fontSize: 0.75rem
    fontWeight: 400
    lineHeight: 1.5
rounded:
  sm: 4px
  md: 6px
  lg: 12px
  full: 9999px
spacing:
  xs: 4px
  sm: 8px
  md: 16px
  lg: 24px
components:
  page:
    backgroundColor: "{colors.background}"
    textColor: "{colors.on-surface}"
    typography: "{typography.body-md}"
  header:
    backgroundColor: "{colors.inset}"
    textColor: "{colors.on-surface}"
  panel:
    backgroundColor: "{colors.overlay}"
    textColor: "{colors.on-surface}"
    rounded: "{rounded.lg}"
    padding: "{spacing.md}"
  box:
    backgroundColor: "{colors.surface}"
    textColor: "{colors.on-surface}"
    rounded: "{rounded.md}"
  box-header:
    backgroundColor: "{colors.raised}"
    textColor: "{colors.on-surface}"
    typography: "{typography.headline-md}"
    height: 44px
  caption:
    backgroundColor: "{colors.surface}"
    textColor: "{colors.muted}"
    typography: "{typography.body-sm}"
  button-primary:
    backgroundColor: "{colors.primary}"
    textColor: "{colors.on-primary}"
    typography: "{typography.label-md}"
    rounded: "{rounded.sm}"
    height: 32px
  button-primary-hover:
    backgroundColor: "{colors.primary-hover}"
    textColor: "{colors.on-primary}"
  button-secondary:
    backgroundColor: "{colors.button}"
    textColor: "{colors.on-surface}"
    typography: "{typography.label-md}"
    rounded: "{rounded.sm}"
    height: 32px
  button-secondary-hover:
    backgroundColor: "{colors.button-hover}"
    textColor: "{colors.on-surface}"
  button-danger-final:
    backgroundColor: "{colors.danger}"
    textColor: "{colors.on-primary}"
  button-danger:
    backgroundColor: "{colors.button}"
    textColor: "{colors.error}"
    typography: "{typography.label-md}"
    rounded: "{rounded.sm}"
    height: 32px
  input:
    backgroundColor: "{colors.surface}"
    textColor: "{colors.on-surface}"
    rounded: "{rounded.sm}"
    height: 32px
  input-border:
    backgroundColor: "{colors.control}"
    height: 1px
  pill:
    backgroundColor: "{colors.raised}"
    textColor: "{colors.on-surface}"
    rounded: "{rounded.sm}"
  pill-good:
    backgroundColor: "{colors.good-surface}"
    textColor: "{colors.good}"
    rounded: "{rounded.sm}"
  pill-warn:
    backgroundColor: "{colors.warn-surface}"
    textColor: "{colors.warn}"
    rounded: "{rounded.sm}"
  pill-error:
    backgroundColor: "{colors.error-surface}"
    textColor: "{colors.error}"
    rounded: "{rounded.sm}"
  mark-old:
    backgroundColor: "{colors.old}"
    height: 2px
  mark-new:
    backgroundColor: "{colors.new}"
    height: 2px
  focus-ring:
    backgroundColor: "{colors.focus}"
    height: 3px
  divider:
    backgroundColor: "{colors.line}"
    height: 1px
---

## Overview

Engineers open this page while real users are on the service being moved. They need three
answers at a glance: where do the requests go, is it healthy, and is there something for me
to do? Afterwards they need a fourth: was it worth it?

It should feel like a part of GitHub: dense, calm and exact. Boxes with a header bar, small
type, thin lines, and no space that doesn't separate two things.

One element is Ferry's own. The box at the top of a migration shows the requests on their way
to the old and the new service in the real proportion, and below them the steps, joined like
the jobs of a workflow. Everything around it stays quiet.

## Colors

The colors are GitHub's, from its light and its dark theme, because the people who use Ferry
look at those all day.

- **Primary** is GitHub's green, for the next step. One per screen.
- **Old (orange) and new (blue)** always and only mean the two services: in the channel, the
  charts, the bars and the logo. The pair was checked for color blindness and contrast. That
  is why the selected tab has a line in the color of the text, not in GitHub's orange.
- **Inset** is the header and the navigation, which frame the page. **Raised** is the header bar of a box, and hover. **Surface** is
  everything else. **Overlay** is what opens above the page.
- **Button** is for every action that isn't the next step.
- **Good, warn, error** are the state of something, always with an icon or a word. **Danger**
  fills only the state of a migration that went back, and the last click of a risky action.
- **Muted** is for labels and times. Never for something a person has to act on.
- **Code** colors are GitHub's too. They only appear inside code, and comments there are muted.
- **Focus** is the focus ring, a ticked box, and the state of a migration on its way.

`dark` holds the same roles for a dark screen. People can choose a theme in the account menu;
without a choice, the system decides. One value differs from GitHub: the green button is
darker when pointed at in the dark theme, because white text on GitHub's is hard to read.

The dashboard's CSS uses these names as variables. A test compares the two.

## Typography

Mona Sans, one variable font, at 14px. Weight makes the hierarchy, not size: a title is only
20px. The sign-in page alone has a large one. Monospace is for paths, IDs and commands.

## Layout

The page uses the whole width of the screen, with 24px at its edges. Each side has a job:

- **Left, 256px:** the navigation, in the color of the header. It stays in place and leads to
  the migrations, the activity, the people, and each recent migration with its state.
- **Middle:** the work, in boxes. Between boxes are 16px, and inside them 16px at the sides.
- **Right, 288px:** facts to look up, without boxes: what the next step waits for, the
  rollback guard, checks, proxies and the setup.

From 1700px the facts take two columns, so that the charts don't stretch. Below 1180px they
move under the work. Below 1000px the navigation becomes a row above the page. Below 760px
panels open as a sheet from the bottom, and tables keep only their most important columns.

A migration has six tabs: Overview, Differences, Performance, Decisions, Requests and Code. The
title with the state and the actions is the same on all of them. Code uses the whole width,
because two listings need it.

## Elevation & Depth

Edges do the work: a 1px line around and between parts. Only things that open above the page,
such as an action's panel or a tooltip, have a shadow. Nothing glows.

## Shapes

6px on boxes and controls, 12px on what opens above the page. States and counters are round,
as on GitHub.

## Motion & Micro-interaction

- **The channel** shows one mark for each request, up to 24 per second. While comparing, hollow
  copies go to the new service. During a database switch, requests queue in front of Ferry.
- A request is a short streak with a fading tail.
- The current step pulses, shares count to their new value, and panels rise 4px in 140ms.
- The channel can be stopped, and stands still for people who prefer reduced motion.

## Voice & Content Strategy

Plain words and full sentences: "Start comparing", not "Init shadow phase". A button says what
happens, its panel says what users will notice, and the message afterwards says that it
happened. An error says what to do next.

A report starts with its result as a sentence. It says "so far" while it can still change, and
"not known" instead of a number that too few requests support.

## Components

- **Actions** open a panel that explains them and asks for an optional reason. The next step
  is filled. Risky ones are red text, and filled red only for the last click.
- **Steps** are buttons. Choosing one explains it. Finished ones say how long they took. On
  small screens the names are left out, because the line above says the current one.
- **The figures** above the chart show old and new side by side. Choosing one draws it in the chart.
- **The rollback guard** shows how much of the evidence for going back there is.
- **Before and after** is the performance report in three figures. The report itself adds how
  the times are spread, how they went during the whole move, and each route.
- **Before the next step** lists everything the step waits for. A time is an estimate and says
  so. If a person has to act, the line has a warning icon.
- **The approval message** appears under the tabs while a database switch waits for a second
  person. It says who requested it and who can approve it, and tells that person what to choose.
- **Differences** are grouped by route, the worst first. They name fields, never values.
- **The way of a request** is one bar for each thing that happened, on one time scale, in the
  color of the service. A thin line marks when the user had the answer.
- **Why it went there** is a list of links in a chain: request, settings, the person or rule
  that made them, evidence.
- **Code side by side** is one box for each route, the old service left and the new one right,
  with line numbers. Only the first is open. Below 1000px the two sides are stacked.
- **Activity** is one line for each change: what, where, who and when.
- **The evidence chart** explains a rollback: one line against a dashed limit, with the
  traffic share of each step along the top. Gray covers the time that a replay can't know.
- **The chart** shows the last five minutes. The pointer or the arrow keys read out both services.
- **Lists** show a migration in one row: state, name, addresses, steps and share.
- **Checks** have an icon for good, bad and not yet, and a sentence.
- **The new migration form** is guided. JSON shows the same configuration, for everything else.

## Do's and Don'ts

- Do keep text at a contrast of 4.5:1 or better, controls at least 32px high, and 44px on phones.
- Do make every page work with a keyboard, without JavaScript and at 360px.
- Do start bars and lines at zero, and say so where a scale is not even.
- Don't show a state by color alone.
- Don't leave a side of the page empty, and don't fill it with decoration. Put facts there.
- Don't use orange for anything but the old service.
- Don't add a second animated element next to the channel.
