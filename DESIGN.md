---
name: TailConnect
description: Remote desktop and meetings for your own devices and the people you help.
colors:
  canvas: "#081831"
  rail: "#051329"
  surface: "#102442"
  surface-hover: "#193458"
  surface-active: "#224269"
  inset: "#07162d"
  stage: "#030a17"
  ink: "#f1f9ff"
  ink-2: "#c0d2ee"
  ink-3: "#9eb3d5"
  accent: "#3af9ce"
  accent-hover: "#a0ffe5"
  accent-ink: "#051935"
  accent-soft: "rgba(58, 249, 206, 0.13)"
  accent-text: "#86ffdf"
  live: "#63e297"
  warn: "#ffc060"
  danger: "#ff7d88"
  danger-ink: "#380b1a"
  light-canvas: "#f5f8ff"
  light-rail: "#eaf1ff"
  light-surface: "#ffffff"
  light-surface-hover: "#edf3ff"
  light-surface-active: "#dae7ff"
  light-inset: "#edf3ff"
  light-stage: "#030a17"
  light-ink: "#051935"
  light-ink-2: "#405578"
  light-ink-3: "#506589"
  light-accent: "#124ff5"
  light-accent-hover: "#1630cd"
  light-accent-ink: "#ffffff"
  light-accent-soft: "rgba(18, 79, 245, 0.11)"
  light-accent-text: "#103fcd"
  light-live: "#07865b"
  light-warn: "#ad6300"
  light-danger: "#c72c49"
  light-danger-ink: "#ffffff"
typography:
  display-wide:
    fontFamily: "Montserrat Variable, Montserrat, system-ui, sans-serif"
    fontSize: "36px"
    fontWeight: 700
    lineHeight: 1.25
    letterSpacing: "-0.01em"
  display:
    fontFamily: "Montserrat Variable, Montserrat, system-ui, sans-serif"
    fontSize: "32px"
    fontWeight: 700
    lineHeight: 1.25
    letterSpacing: "-0.01em"
  guest-title:
    fontFamily: "Montserrat Variable, Montserrat, system-ui, sans-serif"
    fontSize: "28px"
    fontWeight: 600
    lineHeight: 1.25
    letterSpacing: "-0.01em"
  brand:
    fontFamily: "Inter Variable, Inter, system-ui, sans-serif"
    fontSize: "25px"
    fontWeight: 700
    letterSpacing: "-0.025em"
  code:
    fontFamily: "Montserrat Variable, Montserrat, system-ui, sans-serif"
    fontSize: "24px"
    fontWeight: 600
    letterSpacing: "-0.01em"
  dialog-title:
    fontFamily: "Montserrat Variable, Montserrat, system-ui, sans-serif"
    fontSize: "22px"
    fontWeight: 700
    lineHeight: 1.25
    letterSpacing: "-0.01em"
  device-name:
    fontFamily: "Montserrat Variable, Montserrat, system-ui, sans-serif"
    fontSize: "clamp(17px, 1.8cqi, 21px)"
    fontWeight: 700
    lineHeight: 1.25
    letterSpacing: "-0.01em"
  title:
    fontFamily: "Montserrat Variable, Montserrat, system-ui, sans-serif"
    fontSize: "20px"
    fontWeight: 700
    lineHeight: 1.4
    letterSpacing: "-0.01em"
  navigation:
    fontFamily: "Inter Variable, Inter, system-ui, sans-serif"
    fontSize: "17px"
    fontWeight: 600
  input:
    fontFamily: "Inter Variable, Inter, system-ui, sans-serif"
    fontSize: "16px"
    fontWeight: 400
    lineHeight: 1.5
  body:
    fontFamily: "Inter Variable, Inter, system-ui, sans-serif"
    fontSize: "15px"
    fontWeight: 400
    lineHeight: 1.5
  detail:
    fontFamily: "Inter Variable, Inter, system-ui, sans-serif"
    fontSize: "14px"
    fontWeight: 400
  button:
    fontFamily: "Inter Variable, Inter, system-ui, sans-serif"
    fontSize: "14px"
    fontWeight: 600
  label:
    fontFamily: "Inter Variable, Inter, system-ui, sans-serif"
    fontSize: "13px"
    fontWeight: 600
rounded:
  control: "999px"
  thumbnail: "10px"
  field: "12px"
  group: "16px"
  media: "17px"
  card: "24px"
spacing:
  xs: "4px"
  sm: "8px"
  md: "12px"
  lg: "16px"
  xl: "20px"
  2xl: "24px"
  3xl: "32px"
components:
  button-primary:
    backgroundColor: "{colors.accent}"
    textColor: "{colors.accent-ink}"
    typography: "{typography.button}"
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
    padding: "0 16px"
    typography: "{typography.button}"
  button-ghost:
    textColor: "{colors.ink-2}"
    rounded: "{rounded.control}"
    height: "40px"
    padding: "0 16px"
    typography: "{typography.button}"
  button-danger:
    backgroundColor: "{colors.danger}"
    textColor: "{colors.danger-ink}"
    rounded: "{rounded.control}"
    height: "40px"
    padding: "0 16px"
    typography: "{typography.button}"
  navigation-current:
    backgroundColor: "{colors.accent-soft}"
    textColor: "{colors.accent-text}"
    rounded: "{rounded.control}"
    typography: "{typography.navigation}"
  filter-selected:
    backgroundColor: "{colors.accent}"
    textColor: "{colors.accent-ink}"
    rounded: "{rounded.control}"
    typography: "{typography.button}"
  group:
    backgroundColor: "{colors.surface}"
    textColor: "{colors.ink}"
    rounded: "{rounded.group}"
  card:
    backgroundColor: "{colors.surface}"
    textColor: "{colors.ink}"
    rounded: "{rounded.card}"
  field:
    backgroundColor: "{colors.inset}"
    textColor: "{colors.ink}"
    rounded: "{rounded.field}"
    height: "48px"
    typography: "{typography.input}"
    padding: "0 16px"
  search:
    backgroundColor: "{colors.inset}"
    textColor: "{colors.ink}"
    rounded: "{rounded.control}"
    height: "44px"
    typography: "{typography.input}"
    padding: "0 16px 0 44px"
---

# Design System: TailConnect

## Overview

**Creative North Star: "Pointer T"**

TailConnect feels like a calm native app. A tinted navigation rail and fine dividers organise
computers, meetings and settings. During a session the remote screen fills the window. Floating
controls identify the connection and show who can view or control the screen.

The app logo and browser tab icon follow the active palette. In light mode the T uses
the accent colour and the cursor uses the primary text colour. In dark mode they swap
roles. The tab icon uses the compact cut with a wider gap between the shapes. The
website and packaged launcher icons keep the original **Pointer T** colours.

**Key Characteristics:**

- One accent marks actions, selections and keyboard focus.
- Shared surfaces group related rows with a single outer edge.
- Montserrat names the computer or task. Inter carries controls, status and data.
- A compact pill dock keeps the round red End or Leave button separate.
- Pointer T is the default palette. Each of the five palettes has light and dark modes.

## Colors

Pointer T takes its colours from `apps/web/src/components/pointer-t.json`. In light mode,
the cobalt letter supplies the action colour and the navy pointer supplies the ink. In dark
mode, the mint pointer marks actions and the ice-white letter supplies the ink.

The tokens above show Pointer T dark and its `light-` counterparts. The app reads
`data-palette` and `data-theme` in `apps/web/src/index.css`. Follow system mode by default
and honour saved choices of Sea Glass, Dusk, Paper Crane or Ribbon.

- **Canvas, rail, surface, inset** distinguish the workspace, navigation, grouped content and fields.
- **Stage** is near-black in every theme, so a remote screen always sits on a neutral ground.
- **Accent** fills primary actions and the selected availability filter. Use the soft tint for
  the current page, selected layout and active session tools. Pair that tint with `accent-text`.
- **Live / warn / danger** indicate availability, pending attention and errors. Danger also
  identifies recording and destructive actions. Use the matching text shade on soft fills.
- Text uses `ink`, `ink-2` and `ink-3`. All three pass 4.5:1 on canvas and surface.

**The Status Rule.** Pair colour with words and a dot or icon wherever people decide whether
to connect, admit someone or grant control.

Use the Tailwind names (`bg-canvas`, `bg-surface`, `text-ink-2`, `bg-accent`, `text-danger-text`).
Never write a raw colour in a component.

## Typography

- Montserrat Bold names pages, dialogs and computers. Page headings grow from 32px to 36px
  at 1280px. The phone header uses 20px. Computer names scale with directory width.
- Montserrat Semibold sets guest titles and PIN digits. Use tabular numbers for codes, addresses,
  timers and counts.
- Inter carries the wordmark, navigation, body text, controls and smaller details. Use sentence
  case and let translated labels wrap. Reserve monospace for technical output.

## Layout

- From 768px, the rail holds navigation, session resume, network tools, guest invitations and
  this computer. Its width steps through 248, 268, 288 and 316px at 768, 1024, 1280 and 1536px.
  Rail and main content scroll independently. Keep the Mac window's 28px drag strip clear.
- Below 768px, host and network controls move to the header. Put the three destinations in
  bottom navigation above the safe area and show meeting actions above the computer list.
- Computers and Meetings share a centred column (1496px maximum). Settings uses 1240px, with
  sticky section navigation from 1024px and a native selector below. Side padding steps from
  16px to 24px at 768px and 32px at 1280px.
- The directory defaults to a list. Align identity, status, address and actions. At a **directory
  width** of 920px or less, stack status over address. At 690px or less, stack search above
  filters and place actions below each computer's details. Grid view remembers the local choice
  and fits as many 320px columns as space permits, shrinking to one on narrow screens.
- Sessions fill the window. Keep the connection summary at the top left. During a meeting
  or when presenting, centre the dock at the bottom. When viewing another screen, put the
  local dock beside the summary or just below it on narrow screens. Keep the bottom of the
  shared picture available for the presenter's controls. Open one panel at the right
  (360px wide, full screen below 640px).

## Elevation & Depth

Use a subtle border and hairline dividers for flat directory, meeting and settings groups.
`shadow-control` lifts filled buttons, `shadow-card` lifts standalone surfaces such as guest
entry, and `shadow-dock` separates dialogs, session panels and controls from their backdrop.

**The Glass Rule.** Reserve translucent, blurred surfaces for legibility over video or imagery.
Keep ordinary lists and settings opaque.

## Shapes

- Use pills for navigation, search, availability filters, standard buttons and the dock.
  Use 12px corners for fields, PIN slots and actions in dense rows.
- Groups, guest entry and the session summary use 16px corners. Dialogs and floating panels
  use 24px corners. Media inside panels uses 17px corners.
- List thumbnails have 10px corners and an 8∶5 crop. Grid pictures span the top edge of
  their group with a 2∶1 crop.
- Use Lucide icons, typically 16–24px. Keep the Pointer T artwork intact.

## Components

- **Buttons.** Use primary for the main action in a row or form, quiet for the alternative,
  ghost for supporting tools and danger for destructive actions. Standard heights are 32px,
  40px and 48px. Keyboard focus uses a 2px accent outline with a 2px offset.
- **Computers.** Keep search, availability filters and the list/grid switch distinct. The name
  and chevron open details. Pair Connect with View only when direct control is available.
  Otherwise show Join for a reachable peer or Wake for a configured offline target. Use the
  glass computer illustration unless an allowed last-seen frame exists on the viewing device.
  Apply the Pointer T tint only to stock monitor and laptop artwork.
- **Meetings.** Keep invitation scope and PIN requirements beside sharing tools. Show the
  current meeting first and ended meetings last. Confirm before ending for everyone.
- **Settings.** Lead with the host and required checks that need attention. Put the remedy
  beside the check. Keep passing checks expandable.
- **Appearance.** Preview each palette in the current mode with its own logo, miniature rail,
  content row and action button. Mark the selected palette with an accent ring and a check.
- **Guest entry.** Centre one group in a column up to 528px wide. Keep the meeting and host
  above the name and optional six-digit PIN, grouped in threes. Show waiting, refusal or retry
  in the same place. On the host, separate Admit for viewing from Allow control and Decline.
- **Dialogs.** Centre native home dialogs (448px maximum, 672px wide variant). Invite options
  can anchor beside their trigger on desktop. Escape closes and focus returns to the opener.
- **Session.** Show the target above the access or connection state, beside People and
  connection statistics. Offer Request control when eligible. Use People to manage access.
  Keep pending requests visible through counts and notices.
- **Dock.** Use 36px icon buttons with tooltips and accessible names, or 44px targets
  for touch. Put End or Leave at the far right with at least 32px of clear space from the
  dock. Ask for confirmation before disconnecting. Below 580px, move Chat, People, Files
  and privacy into More and show pending counts on More. Fit the shared picture
  below the viewer's controls. At native resolution and in fullscreen, reveal controls at
  the edges without shifting the picture.

## Do's and Don'ts

- Do give each independent row or form one clear primary action.
- Do localise visible strings through the guest and host language files.
- Do keep session controls visible with reduced motion enabled.
- Do keep touch targets at 44px or more on phones.
- Don't reshape Pointer T or apply a single tint to both the letter and the cursor.
- Don't use gradient text, decorative glass, nested cards or small all-caps labels.
- Don't expose key codes, typed text or clipboard contents in logs, telemetry or errors.
- Don't introduce extra icon sets or decorative typefaces.
