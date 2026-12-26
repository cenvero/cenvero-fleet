# The apps for Mac and Windows

The desktop apps show and control your fleet. They are user interface only: the work is done by
the fleet controller on the same computer, the same `fleet` you use in a terminal. Everything you
do in the app, you can do there too, with the same rules, approvals and audit log.

> The apps are part of the next release. Linux has the command line, the terminal dashboard and
> the web console.

## Installing

1. Open the app.
2. If fleet is not on the computer yet, the app says so and offers **Install Fleet**. It downloads
   the current release, checks both of its signatures and puts it where the installer would:
   `/usr/local/bin` if you may write there, otherwise `~/.local/bin`. It needs no administrator.
3. The app creates fleet's keys and settings, starts the controller and connects.

If fleet is there already, the app uses it with all your servers. It looks in the places where
Homebrew, WinGet and the installer put it, and it starts only a program that nobody but you or the
system can change.

## Two updates

| | What it is | How it updates |
|---|---|---|
| **Fleet controller** | `fleet` on this computer, and the agents on your servers | Settings, *Update Fleet*, or `fleet update apply`. With Homebrew or WinGet the app shows the command to use |
| **The app** | Only the windows you see | Settings, *Update the app*. It has version numbers of its own |

Both come from the same signed list of releases and need two signatures, a classic and a
post-quantum one. Neither can go back to an older version unnoticed.

## Security

- The app talks to the controller over a private connection inside your computer that only your own
  user account can open. There is no network port and nothing a website could reach. See
  [the app API](app-api.md#security).
- The app keeps no keys, no passwords and no list of servers. An SSH password you type when you add
  a server goes to the controller once and is not stored.
- `fleet config set app.enabled off` closes the connection, for computers on which nobody should
  use the app.

## When something does not work

- **"Fleet doesn't answer"**: run `fleet app connect` in a terminal. It says what is wrong.
- **"This copy of Fleet can't be trusted"**: other users of the computer can change the program
  file. Install it again, or take the write permission away from them.
- **"Fleet needs an update"**: the installed version is from before the apps. *Update Fleet* keeps
  everything you have set up.
- **The terminal is missing for a server**: it needs a server in direct mode.
