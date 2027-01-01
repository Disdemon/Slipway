# ADR-125: Hardening the panel

- **Status:** Accepted
- **Date:** 2026-12-31

## Context

DokForge's panel can run anything on every server as root. Before people trust it with
servers that matter, we went through the published security advisories of the platforms that
do the same job, and through our own code with each kind of hole in mind: who may ask for
what, where a request goes that DokForge makes for somebody, what an image or a repository
can claim about itself, and what a stranger can do without signing in.

Most of it held. Commands never pass through a shell with names in them, secrets are
encrypted and never shown, and every route checks a role and a project. This is what did
not hold, and what we decided about it.

## Decision

### A secret goes only where it was given for

Each of these could be pointed at another server while DokForge kept the saved secret and
sent it there: a service's git repository, the mail server, a template catalogue, a sign-in
provider. A Developer may change a repository, and could so read a git token that nobody
can look at otherwise.

**A saved secret is tied to its address.** With another address it has to be given again. The
git token of a service is dropped when its repository changes, and a build of the old one
gets the token only if the repository is still the same.

### Addresses that people type

dokd and the agents make requests to addresses from people: a repository, a webhook, a
bucket, a sign-in provider. They run next to programs that answer only the server itself,
and to the address where a cloud hands out a server's credentials.

**The address is checked when DokForge connects**, after its name was looked up, so neither a
name that points inside nor a redirect gets by. How strict depends on who sets it:

| Set by | May not lead to |
|---|---|
| Admins | the cloud's metadata |
| Developers | that, and the server itself |
| Anyone (sign-in of AI tools, uptime checks) | anything but the public internet |

Private networks stay allowed for members, because that is where many keep their own git
server.

### What an image or a name claims

DokForge knows its containers by their labels, and a container takes over its image's labels.
An image could so pass for another project's database. **DokForge now empties every label of
its own that an image brings.**

Names of containers and volumes are made of the project's, the environment's and the
service's name. Three things followed from that:

- A project called `proxy` with a volume `data` got the edge proxy's volume, which holds the
  certificates' keys. It now gets another name.
- An image DokForge built runs only in the project it was built for.
- A volume outlives its project, so that deleting by mistake loses nothing. The name stays
  reserved for that project, or another one could come by its files.

### The Owner decides who is the Owner

An Admin cannot change the Owner. But an Admin could add a sign-in provider of their own that
says anybody's email address. **Only the Owner adds an OpenID Connect provider**, changes its
issuer, or trusts addresses it has not checked. Google and GitHub are not affected: they say
only what they have checked.

### Signing in

**Attempts are counted before they are tried**, so that many at once do not get past the
limit together. Counting by email address alone let anybody lock a member out by guessing
wrong on purpose. Now an address gets ten tries in 15 minutes, a whole IPv6 network counts
as one address, and a member still gets in from where they have signed in before, whatever
others do.

**An open terminal, and live updates, end with the right to them.** They were checked when
they opened. Now they are checked every 15 seconds.

An API token can no longer turn on two-factor sign-in, which would lock its member out.

### Strangers fill nothing

What does not need a sign-in cannot use up the disk or the memory: refused requests are
written to the audit log up to a number per hour, with the rest counted; a webhook's body is
read only after its address is known, and only a few large ones at a time; what anyone not
signed in sends has half a minute to arrive, and a connection without a request is closed
after five; unfinished sign-ins make room for new ones of the same network.

### Viewers and Compose files

A Compose file often has passwords in it. A Viewer, who sees no secrets, could read it. Now
they see that there is one, and what it made.

## Consequences

- Somebody who moves their mail server or repository types a password again.
- A program that runs on the same server and has no address of its own, such as a git server
  on `localhost`, cannot be a service's repository any more. Use its domain or private address.
- A name of a deleted project's volume is taken until a project of that name exists again.
- A test fails when a route is added that nobody has to sign in for, unless it is on a list.

## Alternatives considered

- **A list of hosts that are allowed.** Safer, and nobody would keep it up to date.
- **Refusing private networks for everyone.** It would break servers that build from their own
  git server, which is why many people run a platform of their own.
- **A CAPTCHA at sign-in.** It asks an outside service about each of your members.

## What this is not

We looked ourselves, with tools and a list. It is no substitute for a test by people who do
this for a living and did not write the code.
