# ADR-035: GitLab, Gitea, Forgejo and Bitbucket

**Status:** Accepted

## Context

GitHub has had first-class support since ADR-011: an App that lists
repositories, delivers pushes and pull requests without a webhook per
repository, and marks commits with their builds. Every other host got a
webhook pasted by hand, which only spoke GitHub's format, and no statuses
or comments at all. Our competitors do better:

- **Coolify** connects GitHub through an App and GitLab, Bitbucket and
  Gitea through deploy keys and a manual webhook per resource.
- **Dokploy** connects GitHub, GitLab, Bitbucket and Gitea as providers
  with a token, lists their repositories and deploys on push.
- **Railway and Render** support GitHub (and GitLab on Render) only.

Many teams self-host GitLab or Forgejo precisely because they self-host
everything else; a self-hosted PaaS that only knows GitHub misses them.

## Decision

**A connection per host.** An admin saves one access token per host:
gitlab.com or any self-hosted GitLab, any Gitea or Forgejo server, or a
Bitbucket Cloud workspace (Settings → Git hosts, or `dok git connect`).
DokForge checks the token against the host's API before saving it, records
who it acts as, and seals it like every other secret (ADR-027). Bitbucket
Data Center is not supported: its API is a different product. Connecting
and disconnecting are audited as `git.connect` and `git.disconnect`.

A connection covers the repositories under its address (and its workspace,
on Bitbucket). For those it:

- **lists repositories** in Create, beside GitHub's (`dok git repos`);
- **clones private repositories**: builds, branch lookups and reading
  Compose files and dokforge.toml use its token when the service has none
  of its own. A service's own token still comes first;
- **adds its webhook** to each repository a service or stack is built
  from, once, when the service is saved or the host is connected (audited
  as `git.webhook.add`), and removes them when the connection goes. It
  needs `--public-url`, as the GitHub App does;
- **marks each commit** with its build and deploy, as `dokforge/<service>`,
  linking to the service in the dashboard;
- **comments on merge and pull requests** with their preview links, one
  comment kept up to date (ADR-009).

**One webhook endpoint per connection.** Deliveries go to
`/hooks/git/connections/<id>` and are handled like the GitHub App's: a push
builds the matching services of every project, a merge or pull request
previews every project built from its target branch. Each repository's
webhook has its own secret, an HMAC of the repository under the
connection's secret, so someone who can read one repository's webhook
settings cannot sign deliveries for another.

**Every host's format.** One parser turns GitHub's, GitLab's, Gitea's and
Forgejo's, and Bitbucket's deliveries into a push or a change of a merge or
pull request. The host is told by its headers (Gitea and Forgejo send
GitHub's too, so they are checked first), and each is verified its own way:
GitLab sends the secret itself, compared in constant time; the others sign
the body with HMAC-SHA256. A service's own webhook, `/hooks/git/<id>`,
takes any host's deliveries; `/hooks/github/<id>` keeps working.

| | Push | New commits on a request | Deleted branch |
|---|---|---|---|
| GitLab | Push Hook | Merge Request Hook `update` with `oldrev` | `after` all zeros |
| Gitea, Forgejo | push | `synchronized` | `after` all zeros |
| Bitbucket | repo:push, one change per branch | `pullrequest:updated` with a new head | `new` is null |

Bitbucket names a request's head by a short hash, which DokForge expands
through the API; and it sends `pullrequest:updated` for edits too, so an
update at the commit already previewed changes nothing.

**Forks.** As on GitHub, a request from a fork gets a preview only when
its author can write to the target repository, checked through the host:
GitLab's effective membership (Developer or above), Gitea's collaborator
permission (write, admin or owner), Bitbucket's effective repository
permissions. Bitbucket answers that only to a token with admin rights on
the repository; without one, fork requests get no preview, and DokForge
says why.

**Builds.** BuildKit sends a `GIT_AUTH_TOKEN` as the password of the user
`x-access-token`, which GitHub, GitLab, Gitea and Forgejo accept. Bitbucket
wants `x-token-auth`, so for bitbucket.org the builder passes a whole
`GIT_AUTH_HEADER` instead, scoped to that host like the token.

**Without a connection** a service can still have its own token and a
webhook pasted by hand, now in any host's format; `dok webhook` and the
dashboard name each host's fields. Statuses and comments then work for
gitlab.com and bitbucket.org, whose APIs are at known addresses; a
self-hosted GitLab or Gitea needs its connection for them.

## Consequences

- A self-hosted Forgejo, GitLab or Gitea gets what GitHub has: a repo
  picker, push-to-deploy without touching repository settings, statuses
  and preview comments.
- One token per host acts for every project. Tokens per project, and
  OAuth apps per host, are left for later.
- GitHub keeps its App: its Deployments, installation tokens and
  permission checks need no long-lived token.
- Bitbucket app passwords are being retired by Atlassian, so connections
  take workspace access tokens, which need a paid plan.

## Alternatives considered

- **OAuth apps per host.** Every user would sign in to each host, and
  dokd would need a client registered on each self-hosted server. A token
  is one step and works the same everywhere.
- **Deploy keys over SSH.** Clone only: no webhooks, statuses or comments,
  and BuildKit would need SSH agent forwarding on every builder.
- **Detecting the host type from the URL.** Self-hosted servers can be at
  any address; the admin names the type once, when connecting.
