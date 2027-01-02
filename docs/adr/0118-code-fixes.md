# ADR-118: Fixes of the code, as pull requests

**Status:** Accepted

## Context

A diagnosis ([ADR-013](0013-ai-diagnosis.md)) often finds that the cause is in the app's own
code. The plans of [ADR-039](0039-ai-actions.md) can only roll back or work around that, so the
AI explained the bug and stopped. DokForge already has what a fix needs: the evidence, the
repository, and approvals.

## Decision

**A person asks for it.** The plan after a diagnosis says whether the cause is in the code
(`code_fix`), and the dashboard then offers to write the fix. No alert and no policy starts one:
it costs more than a diagnosis and sends code to the AI provider.

**The model works on a copy in memory.** dokd fetches the archive of the branch's newest commit
from the git host. The model gets tools to list, search and read files, to edit and create them,
and to propose the result. It has no shell and no network, and the code is never run or written
to disk. Limits: 40 rounds, 12 minutes, 10 changed files.

**What it may not touch:** CI files, which run with the repository's secrets; files that hold
secrets, which it cannot read either; lock files, which a tool writes; paths outside the
repository. Secrets in what it reads are taken out, and also in the diff that people read, which
every member of the project sees. An edit is refused when it writes such a mark into a file, adds
what looks like a password or key, or adds invisible characters or ones that change the reading
order: the person who approves would not see them.

**The change is a plan** with one step, `open_pull_request`, and waits as every plan does. Unlike
the others it waits **always**: a policy can turn it off, but cannot let it through. The plan keeps
the diff that people read and the files themselves, and what is pushed is exactly these. The API
token that asked for a plan still cannot approve it.

**Approving opens a pull request** on a new branch from the commit the model read, through the
host's API: GitHub, GitLab, Gitea, Forgejo and Bitbucket. Nothing is pushed before. Undoing closes
it and deletes that branch, unless it is merged. When the host refuses, the plan waits on, so
approving it again is enough.

**The GitHub App keeps reading only, unless told otherwise.** Creating the app has a choice, off
by default, that asks for write access to contents. Apps made before say what to change on GitHub.

The pull request says that an AI wrote it, that a person approved it, and that DokForge has not run
it. It names no member, no server and no dashboard address: the repository may be public.

## Consequences

- The repository's own tests and reviewers judge the change. DokForge makes no claim that it works.
- A push permission widens what a stolen dokd could do. Only who wants code fixes gives it.
- The archive is held in memory while the fix is written, so there are limits on its size.
- Large repositories, or a cause in another repository, end in "nothing to change" with the reason.
- Bitbucket's part was written without its documentation at hand, and no host was tried with a real
  repository yet: the tests use stand-ins.

## Alternatives considered

- **Pushing straight to the branch.** Faster, but skips the tests and the review a team has.
- **Running the app's tests before proposing.** Running code a model wrote needs a sandbox of its
  own on a build server. The host's CI does it already.
- **Cloning with git.** The archive needs no git on the server and nothing on disk.
- **Handing it to an outside coding agent.** One more account and one more place the code goes.
