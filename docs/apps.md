# The apps for Mac and Windows

The apps show your servers and let you look after them with buttons instead of commands. They are
user interface only. The work is done by the **controller**: the program `fleet`, which runs quietly
on the same computer. It is the same one you use in a terminal, so everything you do in an app follows
the same rules, asks for the same approvals and is written to the same log.

You need no account. Nothing about your servers goes to anybody else, unless you set up notifications to a chat.

- [First start](#first-start)
- [Adding a server](#adding-a-server)
- [The window](#the-window), [what the signs mean](#what-the-signs-mean) and [the pages](#the-pages), one by one
- [Search and keyboard](#search-and-keyboard)
- [Settings](#settings) and [the two updates](#the-two-updates)
- [What the app stores](#what-the-app-stores) and [why the connection is safe](#why-the-connection-is-safe)
- [Logs](#logs) and [when something does not work](#when-something-does-not-work)

> The apps are part of the next release. Linux has the command line, the terminal dashboard and
> the web console.

## First start

You need macOS 26 or newer (Apple or Intel processor), or Windows 10 version 2004 or newer (x64 or ARM).

1. Get the app from the project's [releases on GitHub](https://github.com/cenvero/cenvero-fleet/releases).
   Its releases have a tag that begins with `app-v`.
   - **Mac:** open `Fleet-<version>.dmg` and drag Fleet to Applications.
   - **Windows:** start `Fleet-<version>-setup-x64.exe` (`arm64` for ARM) and choose **Install**. It is only for
     you, needs no administrator, and brings all it needs. Fleet is in the Start menu afterwards. The app is not
     signed with a certificate for Windows yet, so Windows can say that it protected your PC. Then choose
     **More info**, **Run anyway**, if you have the file from the page above.
2. If the Fleet CLI, the command `fleet`, is not on the computer yet, the app says so and offers **Install Fleet
   CLI**. One click downloads the current release for your system and processor, checks both of its signatures
   (proof that the project made it), and puts it into `/usr/local/bin` if you may write there, otherwise into
   `.local/bin` in your home folder. It never asks for an administrator. So that new terminal windows find
   `fleet`, that folder is added to your PATH: on a Mac with a marked line in the file your shell reads
   (`~/.zprofile` for zsh), which `fleet self-uninstall` takes out again.

   The page also shows the command for a terminal that installs the same release. If you run that instead, the app
   notices it and goes on by itself. The command needs `jq` and `minisign` on a Mac and offers to install them; it
   may also ask for your password, to put `fleet` into `/usr/local/bin`.
3. The app creates the controller's keys and settings, starts it and connects. That takes about a
   minute and changes nothing on any server.

If the controller is there already, the app uses it, with all your servers. It looks where Homebrew,
WinGet and the installers put it. If it was installed but never set up, the button is **Set up Fleet**.

### Other ways on Windows

- **Without an installer:** unpack `fleet-app_<version>_windows_amd64.zip` (`arm64` for ARM) into a folder of your own,
  and start `FleetApp.exe`. It updates itself there, too.
- **On many PCs:** `Fleet-<version>-setup-x64.exe /VERYSILENT /SUPPRESSMSGBOXES /NORESTART` asks nothing. Run it as the
  user who gets the app. An open app ends and comes back. The status is 0 when it worked; nothing is changed when
  the app has work that is not saved, or when a newer version is installed (`/ALLOWOLDER` installs the older one).
- **Removing it:** Windows *Settings*, *Apps*, *Installed apps*, **Fleet**, *Uninstall*. Only the app goes: the controller, its
  configuration and your servers stay as they are. It asks whether the app's own settings go, too. Without questions:
  `"%LOCALAPPDATA%\Programs\FleetApp\uninstall\unins000.exe" /VERYSILENT`, with `/DELETESETTINGS` for the settings.

## Adding a server

Choose **New server** on the page *Servers*, or press ⌘N (Ctrl+N). There are two ways, because either your computer can reach the
server or the server has to reach your computer.

### A server you can reach

This is the usual way, for a rented server for example.

1. Enter the address your provider shows, such as `203.0.113.10`, and a name, such as `web-01`.
2. Say how to sign in: the user (often `root`), the SSH port (usually 22), and a key file or a password. If the
   user is not `root`, turn on *Use sudo to install the agent*.
3. Choose a **group** if you like, or *New group…* to make one right there. Without a choice it goes into no group; below the field stands where it goes.
4. **Add server.** You see four steps: signing in, installing the agent, starting it, and its first answer.

**Behind it:** Fleet signs in with SSH once and installs its **agent**, a small program that does on the
server what you ask for. The server downloads the agent itself, and Fleet checks its signatures. From then on Fleet
talks only to the agent, on port 2222, with a key of its own. The password is used once and not stored. The
server needs Linux with systemd; for others, install the agent [by hand](getting-started.md#direct-mode-walkthrough).

If a firewall stands before the server, port 2222 has to be open for your computer. *More options* has another port for the agent.

### A server behind a firewall

A computer in a shop or at home often can't be reached from outside. Then the server connects to
your computer instead, so nothing has to be opened in its firewall.

1. Fleet has to accept such connections. In Settings, *Fleet*, set *Where servers that call home reach
   Fleet* to `0.0.0.0:9443`. This counts after the controller has started again: run `fleet stop`
   in a terminal, and the app starts it again by itself.
2. Choose **New server**, *It is behind a firewall*. Enter a name and the address at which the server finds this
   computer. If it is behind a router, that is the router's address, and the router has to pass port 9443 on.
3. **Make the code.** Copy the line into a terminal on the server. It asks for the code there. The server needs
   Linux with systemd, and root or `sudo`.
4. The app says when the server has connected.

**Behind it:** the code is good once and for 24 hours. Fleet shows it only this once and keeps it out of the line you
copy, so it doesn't end up in the server's command history. *What the line does* shows the
whole script. The server stays connected only while the controller runs on an awake computer, so this
way suits a computer that is always on.

Such servers have no terminal and no tunnels in the app.

## The window

Every page works the same way:

- **Left:** seven places. Each says in a second line what is inside, and the one you are in shows its pages below it:

  | Place | What is inside |
  |---|---|
  | **Home** | How everything is, the one thing that matters most now, and what people do most |
  | **Servers** | All servers, and your groups |
  | **Connect** | Terminal, files, two servers side by side, tunnels, one command on many servers, comparing |
  | **Automate** | Playbooks, schedules, scripts, background jobs, templates, AI helpers |
  | **Maintain** | Updates, health, watched files, backups, notifications |
  | **Protect** | Approvals, access, secrets, rules, keys, the audit log. A number says that something waits for your yes |
  | **Activity** | What happened, and when |

  A click on a place shows a large tile for each thing inside, with what it is for and how it stands.
- **Middle:** the page. In a list, pick something with a click. Pick several servers with ⌘-click (Ctrl-click), and actions are for
  all of them. A right-click shows what can be done.
- **Right:** only when you have picked something: its details, with the actions that fit. The cross closes them. Return or a double-click opens the full page.
- **Bottom:** only when something is running, or the app is not connected. Click a part to go there.
- **Search** (⌘K, Ctrl+K) knows every page and everything one can do, in your own words, too.

**Before something important happens, the app asks.** The question names the servers and says what will
happen. *Show what runs* shows the exact command.

**Changes that could lock you out go back by themselves.** This is so for firewalls and ports. A bar at the top counts down
three minutes. Check that you can still sign in (*Open a second shell*, on Windows *Floating terminal*), then press **Keep it**. If you do
nothing, the server undoes the change, even if Fleet can't reach it any more.

**In a small window** the app leaves out what matters least: the side bar goes away (the button at the top brings it back; on Windows its signs stay as long as there is room), lists show fewer columns, and details lie over the list instead of beside it.
Make the window larger and all of it comes back.

### What the signs mean

Colour means that something needs you. Everything that is fine is grey.

| Sign | Meaning |
|---|---|
| Grey dot | Fine |
| Amber triangle | Needs a look soon, such as a disk that is filling up |
| Red square with a cross | The server does not answer, or something failed |
| Dashed grey circle | Waiting: no first reading yet, or its turn has not come |
| Turning wheel | Going on right now |
| Grey tick | Done |
| Small mark on a bar | From here on Fleet warns. You choose where that is in the settings, under *Warnings* |
| A dash instead of a number | Not known. Fleet never shows a guess or 0 instead |

## The pages

### Home

**What it is for:** seeing in one look whether something needs you.

One sentence says how things are: "Ten of your twelve servers are fine". Below it is a tree: your computer on
top, then the groups, then the servers. The ring around a server and the number in it are its processor
load. The orange dots that run along the lines are only a sign of life; they are faster for busy servers. The line to a lost server is
red and broken. With more than 40 servers, each group is one circle.

Below the tree is the one thing that matters most, with its likely cause, what helps, and a button for it. *More things* shows the others.
Then come the things people do most, and now and then one suggestion of something you do not use yet; the cross sends it away for good. *Everything
Fleet can do* shows all of it on one page.

**Behind it:** the controller asks every server for its readings once a minute. It works out problems from them, for example when a disk will be full if it goes on growing like this.

### Servers

**What it is for:** finding a server, and comparing them.

Every server has one line that says how it is. The search finds names, roles and systems, and the buttons beside it show one group.

*View* has the rest: only servers with problems or with updates, *More columns* to sort by processor, memory, disk or updates, *Machines* (what they are made of), and
saving that table as a CSV or JSON file.

**Behind it:** the same data as `fleet server list` and `fleet inventory`.

### A server

Double-click a server to open it.

Its first page says how it is, and has a tile for everything you can do there.

| Page | What it is for |
|---|---|
| **Summary** | How the server is, in one sentence, and its last 24 hours. *More about this server* has what fills the disk, its group and tags, and what happened lately |
| **Services** | Programs that run in the background, such as a web server. Start, stop or restart one |
| **Files** | [Files](#files) of this server |
| **Logs** | What a service writes down, live. The place to look when it does not start |
| **Network** | Which ports can be reached from outside, and the firewall. Opens and closes ports |
| **Health** | A thorough check: disk, load, memory, clock, whether a restart is due, and more |
| **Changed files** | Watches files you choose, such as a configuration. It shows what has changed and can put the old version back |

The menu of a server has *Remove from Fleet*. That removes the agent and the entry. The server and everything on it stay as they are.

**Behind it:** `fleet service`, `fleet port`, `fleet firewall`, `fleet doctor` and `fleet drift`. Windows servers have fewer tabs that work: Fleet can't
manage their firewall or check their health yet.

### Configuration

**What it is for:** changing how Fleet reaches a server, when it has moved to another address for example. It is a tile on the page of the server, and in its menu.

| Part | What it sets |
|---|---|
| **Where Fleet finds it** | The address, the port of the agent, and the key for it. Before it saves this, Fleet connects there. If nothing answers, it asks. If another server answers, it saves nothing |
| **Group** | One that is there, a new one, or none |
| **Signing in over SSH** | User, port and key for installing the agent. *Set it up again…* installs the agent anew, also on another port |
| **Copying files** | The folder for files without one, and how many connections one file uses |

What counts for all servers is in Settings, *Fleet*.

### Two servers

**What it is for:** working on two servers at the same time.

*Connect*, then *Two servers*, shows two of them side by side, always with the same page of both: their services, files, logs, network, health. A click on a name shows another server there.
*Both terminals* opens a terminal on each, and *Both folders* the files of both, also side by side. In a small window the second server stands below the first.

There are quicker ways to it: the tile *Side by side* on the page of a server, and in the list of servers picking two of them with ⌘ or Ctrl. The app remembers which two they were.

### Groups

**What it is for:** servers that belong together, such as those of one shop. You see them together, and can update them or run something on all of
them at once.

*All* comes first and has every server, also those without a group. Below it are your groups, and *No group* when some servers have none.

Choose **New group** at the left, give it a name and tick its servers. *Change group* on its page changes its name and its servers, or
deletes it; the servers stay in Fleet. A right-click on a server puts it into another group.

**Behind it:** a tag of the server, `group=NAME` (`fleet tag`). Without that tag a server is in the group of its tag `env` or
`environment`: `env=prod` is *Production*. Such a group can't get another name in the app, because playbooks and access may go by its tag. *Tags* in the
menu of a server shows and changes all its tags.

### Activity

**What it is for:** finding out what happened when.

Choose an hour, a day, a week or a month. *Filter* shows only one kind of event or one server. *How busy they were*
adds a line for each server: move over it to see all of them at the same moment.

**Behind it:** the stored readings (30 days) and the audit log.

### Updates

**What it is for:** keeping the software on your servers current.

1. **Look for updates** asks every server. You see how many there are, how many are for security, and which
   servers have to restart.
2. **Install all**, or pick a server and install only there. The app asks first.

*One server after the other* is on in that question: Fleet looks at each server after its updates, and if one does not
come back well, the rest is left alone. *Stop* leaves alone those that have not begun.

**Behind it:** the server's own package manager does the work, as a job on the server. It goes on when the
connection breaks or you close the app. Configuration files you have changed are not replaced. *Fleet's own
agents* at the end of the page updates the agents.

### Approvals

**What it is for:** deciding about what somebody else, a script or an AI agent wants to do.

You see who asks, on which servers, and exactly what would run. **Approve** runs it, **Reject** does not.

**Behind it:** requests come from commands with `--require-approval`, such as `fleet exec --require-approval`. See
[command policy and approvals](operations.md#command-policy-and-approvals).

### Terminal

**What it is for:** typing commands on a server yourself.

**A floating terminal** has a window of its own, so you can watch it while you do something else in Fleet. Press *Floating terminal* on this page: next to a server, or above an open
session for a second shell on the same server. It is also in the menu of a right click on a server, in the search, and on ⇧⌘T (Ctrl+Shift+T on Windows). *Keep in front* at its top holds it above all other windows, also those of other apps.
On Windows it is on the page of a server, too. Closing it ends its shell, and there so does closing the main window.

Every session has a tab and goes on while you look at another page. *Second terminal* on Windows shows two rows of tabs side by side. *Details* shows how the server is doing. *Try something risky* takes a
command and one that undoes it; the server runs the second by itself unless you keep the change. *Run on
several servers* sends one command to many servers and puts equal answers together.

**Behind it:** `fleet ssh`. It needs a server that Fleet connects to (not one that calls home) and that is not a Windows server. While
you have a [rule for commands](#security), Fleet refuses terminals, because it can't check what is
typed into them.

### Files

**What it is for:** the files of your computer and of your servers, as in the file manager you know.

It looks and works like the file manager of the system you use, on the Mac as well as on Windows. At the side are the folders of your computer
and your servers; things can be dropped there, too. A folder is shown in detail, as a list or as icons (on the Mac also in columns), and a click on
the head of a column sorts by it. Where you are stands at the lower edge on the Mac, and in the address bar above on Windows: click a part to go
there, or type a path after Ctrl+L.

- **Copy and paste** works between any two places, also with other programs. A file of a server is fetched at the moment in which you paste it there.
  Dragging does the same: within a server things move (with ⌥ or Ctrl they are copied), to another place they are copied.
- **When a name is taken,** the app asks: replace, keep both, or skip. On Windows it can also ask for each one.
- **Copies on their way** stand at the lower edge, and can be stopped.
- **Text files** can be changed in the app (up to 2 MB); one that somebody else has changed meanwhile is not overwritten. On the Mac the space bar
  shows a file. On Windows a double-click on a file of a server shows it, and *Preview* (Alt+P, or the space bar) shows what is in a file beside the list.
  Files of your own computer open in their own programs. The Windows app only reads a file whose lines end in more than one way, because changing it there would change them all.
- Return (Mac) or F2 (Windows) renames. *Get Info* (Mac) or *Properties* (Windows) shows size, date and who may do what, and lets you change that on servers that are not Windows ones.
- **There is no trash on a server:** what you delete is gone, and the app asks first. On your own Windows computer it goes to the recycle bin without a question.
- **Two folders side by side:** *Second folder* on Windows, or the button with the divided window at the top of the Mac app, shows a second one, of another server or of
  your computer. The name above each folder is a menu with all places. Drag from one to the other. *Compare both folders* (in the menu with the dots) shows what is
  different, by content and not by date.
- *Kept the same* copies every change from one side to the other as long as the controller runs. One side leads.
  When a lot would be deleted at once, it waits for your yes.
- The menu with the dots also packs files into an archive, unpacks one, and downloads. **Download** puts a copy into your Downloads folder.
- **What comes from a server is marked,** like a download of your browser: your computer asks before it runs such a program for the first time.
- **"Not shown" at the lower edge** means that the server sends names that a file can't have. Something is wrong with that server or its agent. Characters in a name that
  can't be seen are written out, such as `\u202e`.

**Behind it:** `fleet file` and `fleet sync`. Copies are checked, and go on where they stopped after a break.

### Tunnels

**What it is for:** using something that only a server can reach, such as its database, from your computer.

Choose a server and one of the services Fleet finds there, then **Open tunnel**. Point your program at the address that is shown, such as
`127.0.0.1:15432`. *Open again after a restart* keeps the tunnel.

**Behind it:** the same as `fleet tunnel`, held open by the controller. Only your own computer can use it,
and it connects again by itself.

### Health

**What it is for:** seeing the checks of all servers in one list. Those with something to look at come first. A click opens the checks of that server. *When
Fleet warns* leads to the limits in the settings.

**Behind it:** `fleet health` and `fleet doctor`.

### Watched files

**What it is for:** all servers with files that are watched, and whether they are as they were. A click shows what has changed. *Watch
files* chooses a server and then its files.

**Behind it:** `fleet drift`.

### Automation

| Part | What it is for |
|---|---|
| **Playbooks** | Work written down once and done on many servers: [Fleet's own](playbooks.md), made by picking steps, and your [Ansible playbooks](ansible.md). *Try without changes* says what would happen. A run shows every step on every server, and can be undone where the playbook allows it |
| **Schedules** | Commands that a server runs at set times, also while your computer is off (`fleet cron`) |
| **Background jobs** | A long command that goes on when you disconnect. Come back later for its output (`fleet job`) |
| **Scripts** | Commands you keep, to run on servers you choose (`fleet automation`) |
| **Templates** | What a kind of server needs: its services and open ports. Set up a new one like the others (`fleet template`) |

A playbook can stop and ask you something. The app then sends a notification, and a number beside *Automate* shows that something waits for you.

### Security

| Part | What it is for |
|---|---|
| **Access** | Lets another person, a script or an AI agent use Fleet, with only what you tick, on the servers you choose, until a day you set. The token is shown once; it goes into the variable `FLEET_TOKEN` ([tokens](operations.md#scoped-rbac-tokens)) |
| **Secrets** | Passwords and keys for playbooks and commands, used by name. Nobody can read a value back, only replace it |
| **Rules** | Commands that never run, commands that ask first, and what is hidden in output. *Try a command* says what would happen without running it |
| **Keys** | The key with which Fleet signs in to your servers. Make a new one, or change to one that is also safe against quantum computers |
| **Audit log** | Who did what, on the command line too. *Check the log* says whether somebody has changed it |

Rules protect against mistakes, not against somebody who wants to get around them. As soon as there is a rule for commands, terminals are refused.

## Search and keyboard

**⌘K** (Mac) or **Ctrl+K** (Windows) opens the search. It finds servers, pages, playbooks and things
to do. Type a server and what you want, such as `web-01 restart`. Arrow keys choose, Return runs it, Escape
closes. Anything with consequences still asks first.

| Mac | Windows | What it does |
|---|---|---|
| ⌘K | Ctrl+K | Search |
| ⌘N | Ctrl+N | New server |
| ⇧⌘N | Ctrl+Shift+N | New group (in files on Windows: a new folder) |
| ⌘1 to ⌘7 | Ctrl+1 to Ctrl+7 | Home, Servers, Connect, Automate, Maintain, Protect, Activity |
| ⌘↑ and ⌘↓ | Alt+Up and Enter | In files: to the folder above, and into the one you picked |
| Space | Space | In files: look at the one you picked |
| ⌥⌘N | Ctrl+Shift+N | In files: a new folder |
| Return | F2 | In files: another name |
| ⌘C, ⌘X, ⌘V | Ctrl+C, Ctrl+X, Ctrl+V | In files: copy, cut and paste, also with other programs |
| | Ctrl+L, Ctrl+F | In files: type where to go, and search in the folder |
| | Alt+Enter | In files: size, date and who may do what |
| ⇧⌘. | | In files: show hidden ones |
| ⌘[ and ⌘] | Alt+Left and Alt+Right | Back and forward |
| ⌘+, ⌘−, ⌘0 | Ctrl++, Ctrl+−, Ctrl+0 | Larger, smaller, usual size |
| ⌥⌘I | Alt+Shift+P | Show or hide the details of what you pick |
| ⌘, | | Settings |
| ⌘T | | A shell on the server you picked |
| ⇧⌘T | Ctrl+Shift+T | A floating terminal on it, in a window of its own |
| ⇧⌘F | | The files of the server you picked |
| ⌘U | | Look for updates on the servers you picked |
| ⇧⌘R | | Restart the servers you picked (asks first) |
| | Ctrl+J | What the servers were asked to do |
| | Ctrl+F | Find a server, on the Servers page |
| | Ctrl+T, Ctrl+W | New shell and close it, on the Terminal page |
| ⌘S | Ctrl+S | Save a playbook or a text file. On the Mac also a script or a template |
| ⌘Return | Return | Run the command under *Run on several servers* |

In lists, Up and Down move, Return opens and Escape lets go. In the files of the Windows app, Delete deletes, F5 reads the folder again,
Backspace goes back, Ctrl+Shift+C copies the path, and typing letters jumps to a name.

## Settings

Settings (⌘, on the Mac) has these parts:

| Part | What it is for |
|---|---|
| **General** | Light or dark, text size, notifications on this computer, opening at login, and the menu bar (Mac) or the notification area (Windows, where closing the window leaves the app there) |
| **Notifications** | Messages to a chat channel or your own program, also while the app is closed (`fleet notify`) |
| **Warnings** | From how many percent of processor, memory and disk Fleet warns, and how often it says so again |
| **Backup** | Copies of everything the controller knows, daily or weekly. **Whoever has such a file can sign in to your servers**, so keep it safe |
| **Updates** | [Both updates](#the-two-updates), and whether the agents update by themselves |
| **AI helpers** | Teaches coding agents on this computer to use Fleet (`fleet skill`) |
| **Fleet** | The controller's own settings, the same as [`fleet config set`](configuration-and-storage.md#settings-you-can-change-with-a-command) |

**To restore a backup**, stop the controller and run one command in a terminal. The app starts the controller again, so quit the app first:

```bash
fleet stop
fleet console stop      # only if you use the web console
fleet config restore /path/to/fleet-backup.tar.gz
```

On a new computer, folders that are kept the same, tunnels and backups to a folder of your own are paused afterwards. Look at them in the app and turn them on again.

## The two updates

There are two programs, and they update separately:

| | What it is | How it updates |
|---|---|---|
| **Fleet controller** | `fleet` on this computer. The agents on your servers follow it | Settings, **Update Fleet**, or `fleet update apply`. If Homebrew or WinGet installed it, the app shows their command to use instead |
| **The app** | Only the windows you see, with version numbers of its own | Settings, **Update the app**. It looks once a day and never installs by itself. The new version starts the next time you open the app. A beta of the app also finds newer betas; any other version never does |

Both come from the same signed list of releases, and need two valid signatures: a classic one and one that
is safe against quantum computers. Neither accepts an older version in the place of a newer one. See
[Releases and Updates](releases-and-updates.md).

The updates of your servers' own software are something else. They are on the page [Updates](#updates).

## What the app stores

The app keeps no keys, no passwords and no list of your servers. All of that is with the controller, in
[its folder](configuration-and-storage.md#default-layout).

| | Mac | Windows |
|---|---|---|
| Its own settings: look, text size, what is folded, order of lists, when you last looked | `~/Library/Preferences/com.cenvero.fleet.app.plist` | `%LOCALAPPDATA%\Fleet\App\settings.json` |
| The newest list of releases it has seen, so that nobody can offer an old one | `~/Library/Application Support/com.cenvero.fleet.app/updates` | `%LOCALAPPDATA%\Fleet\App\updates` |

On Windows the settings also have the problems you asked to be reminded of later, which name their servers.

To remove everything: delete the app and these files; on Windows, [uninstall it](#other-ways-on-windows). `fleet self-uninstall` removes the controller with all it
knows. Remove your servers from Fleet first, or their agents stay on them.

## Why the connection is safe

The app talks to the controller's background process (the **daemon**) through a socket: a file that two programs on the same computer use
to talk to each other.

- **Only your own user account can open it.** There is no network port, and nothing a website could reach.
- The app starts only a `fleet` program that you, the system or an administrator put there. It passes over one that other
  users could change or replace, also through one of the folders above it.
- A program on a server can neither read your clipboard nor put something on it. A link in a terminal that says something else than where it leads
  shows its address before it opens.
- A server says what its files are called. The controller and the app check that before they put anything anywhere.
- Everything passes the same checks as the command line: rules, approvals, hidden secrets. The audit log marks
  what was done in an app with `(app)` after your name.
- The app has the same power as you have in a terminal. A program that runs under your account
  could use the connection too, just as it could run `fleet`.
- `fleet config set app.enabled off` closes the connection, for computers on which nobody should use the app.

For developers: it is HTTP with JSON over a Unix domain socket, on Windows too. The app runs `fleet app connect --json` to
start the daemon if needed and to learn where the socket is. [App API](app-api.md) describes all of it, and other
programs may use it as well.

## Logs

| What | Where |
|---|---|
| The controller | `logs/daemon.log` in the [controller's folder](configuration-and-storage.md#default-layout) |
| Its background work: agent updates, backups | `logs/helper.log` and `logs/agent-sync.log` there |
| Who did what | `logs/_audit.log` there; page *Audit log*, or `fleet logs` |
| The Windows app itself | `%LOCALAPPDATA%\Fleet\App\app.log` |
| The Mac app itself | It writes no log. macOS keeps crash reports in the app *Console* |
| The agent on a server | `fleet journal web-01 --unit cenvero-fleet-agent` |

## When something does not work

`fleet app status` in a terminal says whether the controller runs and how the app reaches it.
`fleet errors` lists everything that needs attention, with the command that helps.

| What you see | What to do |
|---|---|
| **Fleet doesn't answer** | Run `fleet app connect`. It says what is wrong. The last lines of `logs/daemon.log` often say more |
| **This copy of Fleet can't be trusted** | Other users of the computer can change the program that is named. Take that right away from them, or delete the file and install Fleet again |
| **Fleet needs an update** | The controller is from before the apps. *Update Fleet* keeps everything you have set up. If Homebrew or WinGet installed it, the app shows the command that updates it there |
| **The app is switched off** | Somebody turned the connection off. `fleet config set app.enabled on` turns it on |
| **Connecting again** | The controller stopped or is starting. The app starts it by itself. What you see is from before |
| **A server does not answer** | Is it switched on, and is port 2222 open for you? Try *Reconnect*. The server may still work for others: only Fleet can't see it |
| **Adding a server stops at "Signing in"** | Check address, user, port and key. Try the same with `ssh` in a terminal |
| **Adding a server stops at "Waiting for its first answer"** | A firewall, often the provider's, blocks port 2222 |
| **A terminal does not open** | See [Terminal](#terminal): the server calls home, or there is a rule for commands. On Windows, terminals also need Microsoft Edge WebView2, which some PCs with Windows 10 don't have: [get it from Microsoft](https://developer.microsoft.com/microsoft-edge/webview2/consumer/) |
| **"Fleet is still open"** when you install or remove the app | It waits for your answer about changes that are not saved. Answer it, or choose *Quit* at its icon in the notification area |
| **The app can't update itself** (Windows) | You may not change the folder it is in. Move it to a folder of your own |
| **A setting has no effect** | *Measure servers* and *Where servers that call home reach Fleet* count after `fleet stop`; the app starts the controller again |

The controller does not start with your computer. The app starts it when it opens, and so does `fleet start`. For
warnings and servers that call home, let the app open at login, or run
[`fleet daemon` as a service](operations.md#controller-daemon).
