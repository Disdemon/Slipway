# ADR-098: Map, cards or list, several apps at once, and projects of one's own

- **Status:** Accepted
- **Date:** 2026-12-25

## Context

The map (ADR-076) shows how a project fits together. With thirty apps people
want to sort by memory instead, or restart five after a change of their
network. And whoever has ten projects wants theirs on top.

## Decision

- A project shows its apps as a **map, cards or a list**, chosen in its header
  and remembered per project on the member's account (ADR-095). The map stays
  what a project opens with. A phone keeps its own list.
- The list **sorts by any column**, hides columns, and drops the less important
  ones where an open app leaves little room.
- **Several apps can be selected**, by their boxes, with Ctrl or ⌘ and a click
  on the map, or from a card's menu. A bar then offers Deploy, Restart, Show on
  Home and Delete. Selected cards also move together.
- The dashboard does these **one after another through the same calls** as for
  one app, and says how each went. There is no bulk API: each app keeps its own
  deploy, audit entry and failure. Apps are deleted before what they refer to.
  Deleting asks for the number of apps to be typed.
- **Projects in the sidebar** can be pinned, colored and dragged, or sorted by
  name or last change. It is each member's own, and Home follows it. Dragging
  uses [dnd-kit](https://github.com/clauderic/dnd-kit) (MIT), which works from
  the keyboard too.

## Consequences

- Closing the page stops what has not begun yet.
- Colors and pins go by the project's name.
