---
name: TailAssist
description: Remote desktop and meetings for your own devices and the people you help.
colors:
  canvas: "#0d2227"
  rail: "#0a1b1f"
  surface: "#173238"
  surface-hover: "#1d3d44"
  surface-active: "#234850"
  inset: "#091a1e"
  stage: "#050d0f"
  ink: "#f4faf7"
  ink-2: "#bcd3ce"
  ink-3: "#9cb8b3"
  accent: "#a8e9d3"
  accent-hover: "#bdf1df"
  accent-ink: "#07302b"
  live: "#5ee0a0"
  warn: "#f3b94f"
  danger: "#f26d6d"
  danger-ink: "#3b0a0a"
  light-canvas: "#f1f7f6"
  light-surface: "#ffffff"
  light-ink: "#0c2a2b"
  light-accent: "#07685e"
typography:
  display:
    fontFamily: "Montserrat, system-ui, sans-serif"
    fontSize: "32px"
    fontWeight: 600
    lineHeight: 1.15
  title:
    fontFamily: "Montserrat, system-ui, sans-serif"
    fontSize: "20px"
    fontWeight: 600
    lineHeight: 1.3
  body:
    fontFamily: "Inter, system-ui, sans-serif"
    fontSize: "15px"
    fontWeight: 400
    lineHeight: 1.6
  label:
    fontFamily: "Inter, system-ui, sans-serif"
    fontSize: "13px"
    fontWeight: 600
    lineHeight: 1.3
rounded:
  control: "999px"
  field: "12px"
  media: "17px"
  card: "24px"
components:
  button-primary:
    backgroundColor: "{colors.accent}"
    textColor: "{colors.accent-ink}"
    rounded: "{rounded.control}"
    height: "40px"
    padding: "0 16px"
  button-primary-hover:
    backgroundColor: "{colors.accent-hover}"
  button-quiet:
    backgroundColor: "{colors.surface-hover}"
    textColor: "{colors.ink}"
    rounded: "{rounded.control}"
    height: "40px"
  button-danger:
    backgroundColor: "{colors.danger}"
    textColor: "{colors.danger-ink}"
    rounded: "{rounded.control}"
  card:
    backgroundColor: "{colors.surface}"
    textColor: "{colors.ink}"
    rounded: "{rounded.card}"
  field:
    backgroundColor: "{colors.inset}"
    textColor: "{colors.ink}"
    rounded: "{rounded.field}"
    height: "48px"
---

# Design System: TailAssist

## Overview

**Creative North Star: "Sea Glass"**

TailAssist looks like a calm native app, not a web page. Surfaces are soft and rounded, the
background is a deep teal, and one pale mint accent marks the single most important action on
each screen. The remote screen is the content: during a session every control floats over it and
fades when the pointer rests.

The logo and app icon use **Pointer T**. On light surfaces the tilted T is cobalt and the
cursor is navy. On dark surfaces the T is white and the cursor is mint, as on the blue app
icon. These colours stay the same across all four palettes. The favicon uses the compact
cut with a wider gap between the shapes.

**Key Characteristics:**

- One accent, used for the primary action and the current page only.
- Large rounded cards (24px) on a tinted canvas; no outlines doing the work of structure.
- Montserrat for names and headings, Inter for everything else.
- Session controls sit in one centred pill dock with a label under each icon; ending the session
  is a separate round red button.
- Four colour themes, each in dark and light. Sea Glass is the default.

## Colors

Colours are CSS variables in `apps/web/src/index.css`, switched by `data-palette` and `data-theme`
on `<html>`. The frontmatter lists Sea Glass dark, plus the light values that differ most. The
other three themes (Dusk, Paper Crane, Ribbon) define the same variables with their own values.

- **Canvas, rail, surface, inset** build depth by tone: rail is darker than canvas, surface is
  lighter, inset (fields, wells) is darkest.
- **Stage** is near-black in every theme, so a remote screen always sits on a neutral ground.
- **Accent** is for the primary action and the active page. Never use it for decoration.
- **Live / warn / danger** carry status only. Each has a `-soft` fill and a `-text` shade that
  passes 4.5:1 on its fill.
- Text uses `ink`, `ink-2` and `ink-3`. All three pass 4.5:1 on canvas and surface.

Use the Tailwind names (`bg-canvas`, `bg-surface`, `text-ink-2`, `bg-accent`, `text-danger-text`).
Never write a raw colour in a component.

## Typography

- `font-display` (Montserrat 600): computer names, page titles, dialog titles, the code digits.
- Default (Inter): body text 15px, secondary text 13–14px, button labels 600.
- Nothing below 13px. No all-caps labels above headings.
- Numbers that change (timers, sizes, codes) use `tabular-nums`.

## Layout

- Desktop: a 324px sidebar (navigation, invite, this computer) and one content column, max
  1200px. On the Mac shell a 28px strip at the top stays empty for the window buttons.
- Phone: top bar and bottom navigation; the content column is full width with 20–24px padding.
- The computer gallery is a grid of tiles (2 columns, 3 from 1920px), each with a 7:4 picture.
- Session: the screen fills the window. Status pill top-left, dock bottom-centre, one 360px panel
  floating at the right (full screen on phones).
- Dialogs are centred, 448px wide (672px for the wide kind), and never nest a card inside a card.

## Elevation & Depth

Depth is mostly tonal. Three shadows exist and each has one job:

- `shadow-control` — a hairline lift under filled buttons.
- `shadow-card` — cards.
- `shadow-dock` — dialogs, session panels and floating session controls.

`.ta-glass` (blurred translucent fill) is only for controls that float over a live screen: the
status pill, the dock, session notices and touch controls. Do not use it on ordinary pages.

## Shapes

- Buttons, chips and the dock are full pills.
- Fields are 12px; code digits 16px.
- Cards and dialogs are 24px; pictures inside a card are 17px so the corners stay concentric.
- Icons come from `lucide-react` only, 16–24px, stroke weight unchanged.

## Components

- **Button** (`components/ui/Button.tsx`): `primary`, `quiet`, `ghost`, `danger`; sizes `sm`
  (32px), `md` (40px), `lg` (48px). One primary and at most one danger button per view.
- **Computer tile** (`features/home/ComputerGallery.tsx`): picture, name, state, one primary
  action. The picture is the last-seen frame when the person allows it, otherwise the glass
  illustration. Last-seen frames stay on the viewing device.
- **Dialog** (`components/home/Dialog.tsx`): native `<dialog>`, focus returns to the opener,
  Escape closes.
- **Session dock** (`features/session/components/FloatingControlDock.tsx`): icon above label,
  less-used actions under More, Leave or End as a separate round red button.
- **Session panel** (`features/session/components/SessionPanel.tsx`): chat, people, files,
  displays, stats. One panel at a time.
- **Status panels**: a soft fill (`bg-surface`, `bg-warn-soft`, `bg-danger-soft`) with an icon,
  one bold line and one explaining line.

## Do's and Don'ts

- Do keep one primary action per screen.
- Do write every visible string through the language files; guests see `locales/*.ts`, hosts
  also load `homeTranslations` and `settingsTranslations`.
- Do respect `prefers-reduced-motion`; the session controls stay visible when it is set.
- Do keep touch targets at 44px or more on phones.
- Don't change the logo or app icon, or recolour them per theme.
- Don't use gradient text, decorative glass, nested cards or small all-caps labels.
- Don't show key codes, typed text or clipboard contents anywhere in the interface or logs.
- Don't add a second icon set or a third typeface.
