# ADR-137: Moving an app over with one press

- **Status:** Accepted
- **Date:** 2027-01-01
- **Amends:** [ADR-120](0120-beside-another-platform.md)

## Context

On a server shared with Dokploy or Coolify, moving one app took five steps in two dashboards, in the
right order: stop the old app but not its database, copy again, switch each domain, and do so for
all apps that use the same database at once. Done in another order, what people saved last is lost,
and nobody notices. When something failed in between, the old app stayed stopped until somebody
came back to it.

ADR-120 said that DokForge never stops or changes an old app. That kept the old side safe, and left
the risky part to people.

## Decision

**Somebody with the role Admin presses Move over, and DokForge does all of it.** It is the only time
DokForge stops an old app by itself, and it starts that again whenever the move does not end well.

**What uses the same moves together.** Apps and databases form a group when one names another: in a
variable, in a path of a domain, in what it waits for, or as parts of one Compose file. The
dashboard names the whole group before it begins. One group moves at a time on each server.

**The steps:**

1. Look at each domain as a visitor would, and keep what it answers.
2. If data was never copied, copy it while the old app runs, and start the new one with it. Most of
   what can go wrong goes wrong here, where nobody notices.
3. Stop the old apps. Their databases go on, as they are copied from. Then look at the domains again:
   if one still answers well, something runs there that DokForge did not find, and the move ends.
4. Copy everything once more.
5. Deploy the apps here again, so that what they do at their start, such as changing tables, is done
   to the new data too. Wait until all run.
6. Ask the server whether an old app runs again. If one does, it may have saved something since.
7. Switch the domains, and wait until they arrive here and answer no worse than before.
8. Turn on the cron jobs, if wanted.
9. Tell the server that the old apps stay stopped for good, until it says that it heard that.

A group without data is switched first and stopped after, so nobody waits.

**After the switch there is no way back into the middle.** Visitors are here and save things, so from
step 8 on neither Stop nor a restart of dokd undoes the move: it is finished instead. Step 9 repeats
until the server answers, however long that takes. Otherwise the server would start the old app again
after ten minutes, next to the new one, in a move that says it is done. An app that runs again by then
is stopped once more.

**Any error, Stop, and a restart of dokd undo it.** The old apps start first and then get their
domains back. dokd keeps each move in `old_moves` before it acts. One that it finds unfinished when
it starts is undone, not carried on: nobody saw how its copy ended. While the server does not
answer, dokd tries again.

**The server does not rely on dokd either.** It stops an app for ten minutes, and dokd renews that
every minute. If nothing comes, the agent starts the app again by itself, also after its own
restart. It keeps what it needs for that in its own folder: how many replicas there were, and the
service's definition in case the other platform removed it.

**A start waits for a stop.** Whoever presses "Go back" at once asks for a start while the app still
stops. The agent does one after the other for each app. Side by side, the start found the app running
and was done, the stop then ended, and the app stayed off.

**What was stopped cannot be cleaned away.** Dokploy deletes stopped containers, unused images and,
if told to, unused volumes every day. So the agent holds the images and volumes of stopped apps with
containers of its own, until the other platform is deleted. It does so before it stops the app: a
first version looked every 20 seconds, and a clean-up in between took the data. DokForge's own
volumes are held all the time for the same reason, as a deploy may stop the old version first. Should
a volume be gone all the same, the app does not go back: Docker would make an empty one, and the app
would seem to have lost everything. The containers and the network of a
Compose app it does not hold: it writes down what they were made with, and makes them again if they
are gone when the app starts.

**What the platform would delete with the app keeps it from stopping.** A swarm, which Dokploy uses,
deletes the container of an app that does not run: with the files in it and with its volumes that have
no name. Neither the copy nor the way back would have them. So the agent looks for such volumes that
are not empty and for SQLite files, and refuses to stop the app.

**Not finding an app is not the same as it being stopped.** If nothing is found, the agent looks
for what runs there with a name like it, and refuses if there is something. If there is nothing, the
app did not run, and the move says so in a note. Dokploy's Randomize, a swarm of Coolify's and the
previews of pull requests at Coolify each have their own names, which DokForge knows.

**A newer deploy wins.** If the old platform deployed the app again while it was stopped, going back
does not make the old container again next to the new one.

**A copy has one owner.** If an earlier copy of the same files still runs, the next one is refused. It
used to get the earlier one's result, which was from before the old app stopped.

**What starts only after another is tried again.** A container in another one's network, such as an app
behind a VPN, is refused by Docker until that one runs. So old apps that did not start are asked again
for as long as others do.

**Go back is there after a move as well**, until DokForge has the ports. It starts the old apps and
then sends the domains there. What was saved here since stays here, and the dashboard says so. If an
old app does not start any more, its domains stay here, and the others of its group stop again. A domain of a moved app cannot go back by
itself, as its old app is stopped.

## Consequences

- Moving is one button, also in `dok nodes beside --move`. Single domains can still be switched by
  hand.
- An app is away for as long as one copy and one start take. That is no shorter than by hand, only
  without the pauses.
- During a move, the ports, the other platform, Docker updates and upgrades of DokForge have to wait.
- The other platform does not know that DokForge stopped an app, and may still show it as running. A
  push to a repository with Auto Deploy on there starts it again. During the move that ends the
  move; afterwards nothing looks for it.
- An app that names its database in none of its variables, files and commands is not seen to use it,
  and moves without it. So the dashboard shows who moves together and which databases nobody seems to
  use. Waiting for a database in the app's settings puts the two together.

## Alternatives considered

- **Keeping the databases in step until the switch.** Nobody would wait. It needs settings in the old
  database that most do not have, works differently for each engine, and covers no files.
- **Carrying on after a restart of dokd.** It saves one try, and can switch visitors to data that
  only half arrived.
- **Turning off Auto Deploy through the old platform's API.** DokForge forgets the key after moving
  in, and it should not need one that can change things.
