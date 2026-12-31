---
title: AI diagnosis and agents
description: Ask Claude in the search box, find out why a deploy failed, approve or undo proposed fixes, and let AI agents work through the MCP server.
sidebar: { order: 16 }
---

Slipway can ask Claude why something failed, using your own Anthropic API key. It can also propose a fix, answer questions in the search box, and AI agents can deploy and inspect through an MCP server. In the Control Center, a service has a **Logs** tab, a failed deploy has a **Diagnose** button, and the sidebar has an **Approvals** inbox.

## Set it up

```sh
echo $ANTHROPIC_API_KEY | slip ai set          # once; or Settings → AI
slip ai set --model <model> --keep-key         # change the model, keep the key
slip ai                                        # show the provider
slip ai rm                                     # forget it and its key
```

The key is read from standard input and never shown again.

## Ask in the search box

Press **Ctrl K** (**⌘ K** on a Mac) and write what you want in your own words, such as:

- Why is checkout slow?
- What changed in storefront today?
- Which server has the most room?
- Give the worker more memory
- Set LOG_LEVEL to debug on the api

Claude looks things up while you watch: logs, metrics, traffic, deployments, alerts, databases and servers. It knows which project or app you have open, and takes further questions. Closing the box does not stop it. Your last conversation stays until you reload the page or sign out.

**Nothing it changes runs by itself**, in any environment and whatever the [policies](#policies) allow:

| You ask for | It waits |
|---|---|
| a memory or CPU limit, the command, the health check, a plain variable, an image | in the review of its environment, with **Review and deploy** below the answer |
| a restart, a rollback, more or fewer replicas | for approval below the answer, and under **Approvals** |

It cannot read or set secrets, delete anything, create apps, or change domains and servers. A policy with `--mode off` for a tool turns it off here too.

Developers and above can ask. It sees and changes only what the person who asks may, and the audit log has who asked and what was looked at (not the words), and names each change "AI, asked by" with their email. Secrets are taken out as [described below](#what-is-redacted). A question uses more of your API credit than a diagnosis when it has to look in many places: it stops after 14 rounds or 5 minutes.

## Diagnose

```sh
slip diagnose --project shop web               # why did the last deploy or build fail?
slip diagnose --project shop --deploy 12 web   # a specific deploy; --build N for a build
slip diagnose --project shop --now web         # the service as it is
slip diagnose --show 3 --prompt web            # an earlier diagnosis, and what was sent
```

### What it reads

A diagnosis is one request to the model. Here the model has no tools, so it cannot run commands or change anything. It gets:

- the service: its image or git source, domains, server, the names (never the values) of its secrets, and its spec;
- the last 10 deploys, and what changed since the last one that succeeded;
- for a build, its commit, status and log;
- the last 300 lines of the container's output, and the output of the failed deploy's container.

Each section is cut to 40,000 characters, keeping the end.

### What is redacted

Before anything is sent, every secret value in the service's environment and the API key itself become `[secret]`. Patterns also mask passwords in URLs, common API keys, JWTs, bearer and basic credentials, private keys, and `key=value` pairs whose key names a password, secret, token or key.

Redaction can miss a secret that looks like none of those. So each diagnosis keeps the exact text that was sent: **What was sent** in the dashboard, or `--show N --prompt`. If your rules do not allow evidence to leave the server, do not turn this on.

## Proposed fixes

After a diagnosis, Slipway asks the model for the smallest plan that fixes the problem: **at most five steps**, each one undoable.

| Step | Undone by |
|---|---|
| restart the service | nothing to undo |
| roll back to a deploy | rolling back to the deploy before |
| scale (1 to 10 replicas) | scaling back |
| set a plain variable | setting the old value, or removing it |
| remove a plain variable | setting the old value |

These steps never delete anything, open a shell, or touch secrets or `SLIPWAY_` variables. Steps that fail a check, such as scaling a database, are dropped and the plan says why. A plan proposed but not approved expires after 24 hours.

### Fixes of your code

Some failures have their cause in the app's code. When a service is built from a repository, the diagnosis then has a **Write the fix** button:

1. Claude reads the newest commit of the branch the service deploys, and changes a copy of it. You see what it is looking at, can stop it, and find the files it read listed with the change. It takes up to 12 minutes.
2. The change waits like any other fix, under the diagnosis and under **Approvals**. Read it there, line by line.
3. **Open pull request** pushes it to a branch of its own and opens a pull request (a merge request on GitLab). Tests you run on pull requests run there as for any other.
4. You merge it, or not. Slipway deploys it when you do, if the service deploys on push.

```sh
slip ai fix --project shop worker      # from the newest diagnosis; shows the change
slip ai approve --project shop 13      # opens the pull request
slip ai undo --project shop 13         # closes it, and deletes its branch
```

**Slipway does not run or test the code** the AI wrote. The only checks are on which files change: at most 10, no CI files, no lock files, no files that hold secrets such as `.env`, and nothing outside the repository.

- Nobody but a person can approve it, in any environment and whatever the [policies](#policies) allow. A policy with `--mode off --tools open_pull_request` turns it off.
- Developers and above can ask for a fix. An unapproved one expires after 24 hours.
- The files Claude opens are sent to Anthropic, with secrets taken out as [described above](#what-is-redacted). A fix uses more of your API credit than a diagnosis, as it reads many files.
- The pull request names no member and does not link to your dashboard, as the repository may be public. Its description is Claude's, so read that before you approve too.

**Slipway needs to be allowed to push.** The dashboard says so when something is missing:

| Connection | What it needs |
|---|---|
| GitHub App | the repository permission **Contents: Read and write**. Tick **Let Slipway open pull requests** when you create the app. For one you have, change it on GitHub, then accept the change where the app is installed |
| GitHub, a service's own token | write access to contents and pull requests |
| GitLab | a token with the `api` scope, of someone who may push |
| Gitea, Forgejo | a token that can write to repositories |
| Bitbucket | a token that can write to repositories and pull requests |

### Approval

- Outside production, a proposed fix runs on its own. A [fix of your code](#fixes-of-your-code) never does.
- In production, someone approves it, unless an Admin's policy says otherwise.
- At most 6 plans may run without approval per environment per hour.

```sh
slip ai plans                       # waiting for approval; --all for recent ones
slip ai show --project shop 12      # the steps, what policies decided, how it went
slip ai approve --project shop 12   # let the AI take the steps, as you
slip ai deny --project shop 12
slip ai undo --project shop 12      # put back what the plan changed
```

Developers and above can approve, deny and undo on their projects. Every step is written to the audit log as the AI's (`ai:<who approved>` or `ai:policy #N`), checked against the deploy it made, and can be undone.

### Policies

Admins decide what the AI may do without approval:

```sh
slip ai policies add --environment production --tools restart_service \
  --mode auto --days mon-fri --from 09:00 --to 18:00 --time-zone Europe/Berlin
slip ai policies                    # list them
slip ai policies rm 3
```

`--mode` is `auto`, `approve` or `off`. A policy can be narrowed to a project, an environment, some tools, days and a time window. When several match, the most specific wins, and of equal ones, the strictest. Policies are checked again when a plan is approved and when it starts.

### Investigations on alerts

When an alert about a service fires and an AI provider is set, Slipway starts a diagnosis at once. The alert says the AI is investigating and links to it. At most 10 investigations start per hour.

## MCP server

Agents such as Claude Code, Cursor or the Claude app can work through Slipway's MCP server. It offers tools to list services, projects and servers, read logs, metrics, [followed requests](/guides/following-requests/), traffic between apps, the health of a database, alerts and uptime, diagnose, deploy templates, and back up. Tools that change a service, such as restart, roll back, scale, set a variable or deploy an image, become plans under the same policies. So in production a person approves them, and an agent can never approve its own plan.

No tool deletes anything, restores a backup, or reads secret values.

### Connect a tool

Open **Settings → AI tools** and follow the steps for your tool. All of them come down to one address, `https://<your dashboard>/mcp`. For Claude Code that is:

```sh
claude mcp add --transport http slipway https://<your dashboard>/mcp
```

Then type `/mcp` in Claude Code, choose **slipway** and sign in. Your browser opens the dashboard, which asks what the tool may do:

- **Look, and make changes**, or **only look**. Changes to an app that is there follow the policies above: they wait for approval in production. Adding an app from a template and starting a backup do not wait.
- In **every project** you can open, or in one.

There is no key to copy. The tool gets access that lasts an hour and renews it by itself. That access works only for the MCP server, not for the rest of Slipway's API.

The tools you connected are listed in **Settings → AI tools**, where **Disconnect** ends one's access at once. A tool nobody used for 30 days is disconnected by itself, and so are all of yours when you change your password.

Two things it needs:

- **HTTPS.** Most tools refuse to sign in without it, except on `localhost`. See [Domains and HTTPS](/guides/domains-and-https/).
- **An address the tool can reach.** Claude Code and Cursor connect from your own computer. Claude on the web connects from the internet, so there the dashboard must be public.

Allow a tool only if you just connected it yourself. The page says whether a site vouches for the tool's name, and where your browser goes next.

### Without signing in

A tool that starts a program on your computer can use the CLI, with your `slip login`:

```sh
claude mcp add slipway -- slip mcp
```

A script, or a tool that cannot sign in, takes an API token: `slip tokens create claude --project shop --expires 30d`. Give it to `slip mcp` as `SLIP_TOKEN`, or send it to `/mcp` as `Authorization: Bearer <token>`.

### Scoped tokens

Give an agent a token no wider than it needs. See [Teams and access](/guides/teams-and-access/) for the flags: `--read-only` acts as at most a Viewer, `--project` limits the projects (and acts as at most a Developer), and `--expires` stops it working after a time. When the token cannot write, the tools that change things are left out.

Every tool is a call to Slipway's own API with the token, so the member's role, the token's scope and the audit log all apply.

## Learn more

- [ADR-013: AI diagnosis](/adr/0013-ai-diagnosis/)
- [ADR-039: AI actions](/adr/0039-ai-actions/)
- [ADR-040: MCP server](/adr/0040-mcp-server/)
- [ADR-106: AI tools sign in with your account](/adr/0106-ai-tools-sign-in/)
- [ADR-103: Ask or change, in the search box](/adr/0103-ask-or-change/)
