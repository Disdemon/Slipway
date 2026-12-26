# ADR-101: Logs one can read

- **Status:** Accepted
- **Date:** 2026-12-25

## Context

Logs were lines of text in the order they came. Loggers write fields, as JSON
or logfmt, and those were shown as they are: braces, quotes and the same names
on every line. Lines of several apps looked alike. To find when something went
wrong, one scrolled. And charts went back a week, too short to compare with
last month.

## Decision

- **A line is taken apart in the browser**: its message, or the method and path
  of a request, and its fields. JSON and logfmt are read; other lines stay as
  they are. The stored line does not change.
- **Up to four fields that many lines have become columns.** The page chooses
  them once there are enough lines and then leaves them; people can choose
  others, kept with their preferences. On a phone they stay in the line.
- A line unfolds to all its fields. Each can be searched for or left out, and
  what else was printed in that minute is one click away.
- **A search can also ask for fields of logfmt lines, and for a level**:
  warnings and errors, or errors. The level is guessed by the agent and the
  dashboard with the same rules (`internal/logstore/level.go`, `levelOf` in
  `web/src/logs.ts`). A request is as bad as its answer.
- **Bars show how many lines there were over time**, and how many of them are
  warnings and errors. `GET .../logs/counts` takes what a search takes; each
  server counts its own lines while it reads them, in at most 72 steps. Nothing
  is counted beforehand, so a filter changes the bars too, and there is nothing
  to store. A server stops after 8 seconds and says how far back it got.
- The bars wait for the lines, so that lines never wait for bars. The
  dashboard asks two things at a time, as many as a member may.
- **Apps have a color where their lines are together**, by the order they were
  made in, so that a filter does not change it. There are six, which people who
  see fewer colors can tell apart, then the same six hollow. The name is always
  beside it.
- **The search is in the address of the page**: it can be sent to somebody, and
  pinned to Home (ADR-097) as a panel with its bars and newest lines. A panel
  keeps that address and nothing of the logs.
- **Metrics and requests older than 7 days become one row an hour**, kept for 30
  days, in the tables they were in. Use is averaged and requests are added up,
  so the queries of the charts read both. The advice on a service's memory still
  looks at the 7 days that have every minute.

## Consequences

- An hour's peak is lost after a week: the line shows its average.
- After an upgrade the longer charts fill up day by day.
- 30 days of hours are 720 rows a container, next to 10,080 for its minutes.
- Counting reads as much as the search that finds nothing. A month of a busy
  app is not counted in full; a shorter time or a filter is.
- Agents of an older version answer searches, without levels, which slipd then
  looks at itself. They cannot count: the page says so and shows the lines.
- Pages of an app are still counted from the request logs, so they go back as
  far as those are kept, and say so.

## Alternatives considered

- **Counting lines as they are written.** Fast bars, but only for all lines or
  those of a level: not for a search.
- **A log database** such as Loki or VictoriaLogs. It searches faster, and is
  one more thing with memory and a disk of its own on small servers (ADR-051).
- **A column for every field.** Lines of one app rarely have the same ones.
