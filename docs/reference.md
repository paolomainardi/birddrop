# Reference

- [Commands](#commands)
- [Options](#options)
- [Several devices](#several-devices)
- [The output of a command](#the-output-of-a-command)
- [Where files land](#where-files-land)
- [Clipboard](#clipboard)
- [History](#history)
- [Notifications](#notifications)
- [The right-click menu](#the-right-click-menu)
- [Install without Homebrew](#install-without-homebrew)
- [Updates](#updates)
- [Agent skill](#agent-skill)
- [Problems](#problems)

## Commands

| Command                              | What it does                                                      |
| ------------------------------------ | ----------------------------------------------------------------- |
| `birdcp <file>... <device>:...`      | Sends files. Add `-r` for folders                                 |
| `birdcp clip <device>:`              | Puts the text or image on this [clipboard](#clipboard) on the other device |
| `birdcp history [<device>:]`         | Shows [what this device received](#history), from one device or from all |
| `birdcp - <device>:<name>`           | Sends [the output of a command](#the-output-of-a-command)         |
| `birdcp sync list`                   | Shows the folders in sync. [All the sync commands](sync.md)       |
| `birdcp status`                      | Says whether this device is signed in and ready, and what is missing |
| `birdcp devices`                     | Lists your devices and which are ready                            |
| `birdcp login`                       | Signs in and saves the list of your devices                       |
| `birdcp service install\|uninstall`  | Starts or removes the background service and the right-click menu |
| `birdcp receive`                     | Receives files until you press Ctrl+C                             |
| `birdcp completion bash\|fish\|zsh`  | Prints the completion script of a shell                           |
| `birdcp skill [install]`             | Prints or installs the skill for AI agents                        |

A device can be its full name, a part that matches only one device, or its NetBird address.

In a script, the output is plain text. The exit code is `0` when everything arrived, `1` when something failed and `2` when the command was wrong.

`birdcp status` ends with `0` when the device is ready and `1` when something is missing. With `-json`, `fixes` lists the next steps.

## Options

`receive` and `service install` take the same options:

| Option             | What it does                                                                       |
| ------------------ | ---------------------------------------------------------------------------------- |
| `-inbox <dir>`     | Changes where files land, for example `-inbox ~/Desktop`                           |
| `-max-size <bytes>` | Refuses larger files                                                              |
| `-no-notify`       | Turns off desktop notifications                                                    |
| `-no-clipboard`    | Does not let your other devices replace the clipboard                              |
| `-no-update-check` | Stops looking for new versions                                                     |
| `-port <port>`     | Changes the port, `44144` by default. Pass the same `-port` when you copy to this device |
| `-no-menu`         | Leaves the file manager alone. Only for `service install`                          |

Each `birdcp service install` replaces the one before, so pass all the options you use. Sync and the right-click menu find only devices on the default port.

## Several devices

```sh
birdcp report.pdf desktop: laptop:
birdcp report.pdf all:
```

- The devices come last, and get the files one after the other.
- birdcp checks every name first. A wrong one sends nothing.
- When one device fails, the others still get the files. The exit code is then `1`, and the last lines name the devices to send to again.
- `all:` is every other device that shows `ready` in `birdcp devices`. It names the ones it skips, and they do not count as failures.
- If one of your devices is called `all`, `all:` means only that device.
- A name that ends in `:` is a device. To send a file called `notes:`, write `./notes:`. When both are possible, birdcp asks you to choose and sends nothing.

## The output of a command

```sh
pg_dump db | birdcp - desktop:db.sql
```

- `-` is the output of the command before the pipe. It is sent alone, without other files.
- The name after the `:` is a plain file name. The other device still chooses the folder.
- For several devices, write the name once: `birdcp - desktop:db.sql laptop:`.
- birdcp reads everything before it sends, so the output needs free space in the temporary folder. Set `TMPDIR` to use another one. Nothing stays there afterwards.
- When the command writes nothing, birdcp sends nothing and ends with `1`.

> [!WARNING]
> birdcp cannot see that the command before the pipe failed. If `pg_dump` stops halfway, the part it wrote is sent as `db.sql`. When that matters, make a new file first: `pg_dump db > new.sql && birdcp new.sql desktop:`.

With `set -o pipefail`, the exit code tells you that the command failed, but the file is sent all the same.

## Where files land

- Everything goes to `~/Downloads/birdcp` on the other device. Only that device can change the place, so nothing goes after the `:`, except the name for [the output of a command](#the-output-of-a-command).
- If `photos` is already there, the new folder is called `photos (1)`.
- Links inside a folder are skipped.

When you repeat a copy that stopped halfway:

| You were copying       | The second time                                                     |
| ---------------------- | ------------------------------------------------------------------- |
| A file over about 1 MB | It continues from where it stopped, for up to 7 days                |
| A smaller file         | It starts again                                                     |
| A folder               | It starts again in a new folder, and you can delete the partial one |

## Clipboard

`birdcp clip <device>:` sends plain text and PNG images, up to 32 MB. It replaces what is on the clipboard of the other device, and a notification there says which device it came from. For anything else, save it to a file and send the file.

- **Passwords.** birdcp refuses a clipboard that a password manager marked as secret. Not all of them do.
- **No desktop.** The other device saves the content with the received files, as `clipboard.txt` or `clipboard.png`, and the command says why.
- **Turn it off.** Run `birdcp service install -no-clipboard` on the device that should refuse it.

On macOS, nothing else is needed. On Linux, both sides need `wl-clipboard` on Wayland, or `xclip` on X11.

If a Linux device saves a file while its desktop is on, systemd does not know the display. Run this there, and add it to the startup of the desktop:

```sh
systemctl --user import-environment WAYLAND_DISPLAY DISPLAY XAUTHORITY
```

To send a file that is called `clip`, write `./clip`.

## History

`birdcp history` shows the last 20 files and folders that arrived, the newest first. It says when a file is not there any more. A clipboard is in the list too, without its content.

| Option        | What it does                                      |
| ------------- | ------------------------------------------------- |
| `-n <number>` | Shows more or fewer, `0` for all                  |
| `-json`       | Prints the list as JSON, with the path of each file |

The list is in `history.jsonl`, in the birdcp configuration directory. It stays on this device, and the oldest entries go away before it reaches about 1 MB.

To send a file that is called `history`, write `./history`.

## Notifications

A notification says when a file or a whole folder arrived. `birdcp service install -no-notify` turns them off.

On macOS, `birdcp service install` compiles a small app for them, with the name and icon of birdcp. The first time, macOS asks whether to allow them: choose `Allow`. A click shows the file in Finder.

This needs the command line tools of Apple, which Homebrew installs. Without them, notifications come from Script Editor.

On Linux, they need `notify-send`.

## The right-click menu

`birdcp service install` adds `Send with birdcp` to the file managers it finds:

| File manager     | Where it is                                                        |
| ---------------- | ------------------------------------------------------------------ |
| Finder           | Quick Actions, or Services                                         |
| Files (Nautilus) | Scripts                                                            |
| Dolphin, Nemo    | In the menu                                                        |
| Thunar           | Send To. It asks twice when you select files and folders together. |

The list shows only the devices that can receive now. A notification tells you when the copy is done, or why it failed.

On Linux, it needs `zenity` or `kdialog` to show the list. If you install another file manager later, run `birdcp service install` again.

## Install without Homebrew

Download the archive for your system from the [releases page](https://github.com/paolomainardi/birdcp/releases) and put `birdcp` in a directory of your `PATH`, such as `/usr/local/bin`. Or build it with [Go](https://go.dev/dl/) 1.27 or later:

```sh
go install github.com/paolomainardi/birdcp/cmd/birdcp@latest
```

Each release records which workflow built it. Check a file with the [GitHub CLI](https://cli.github.com):

```sh
gh attestation verify birdcp_*.tar.gz --repo paolomainardi/birdcp
```

Homebrew sets up Tab completion. Without it, add the line for your shell to its startup file:

```sh
eval "$(birdcp completion bash)"   # ~/.bashrc
eval "$(birdcp completion zsh)"    # ~/.zshrc, after compinit
birdcp completion fish | source    # ~/.config/fish/config.fish
```

## Updates

birdcp tells you when a new version is out, with the command for the way you installed it. It never upgrades itself.

After you upgrade, run `birdcp service install` again to restart the background service with the new version.

- The background service asks GitHub once a day. GitHub sees your IP address and your birdcp version, and nothing about your files or devices.
- You see a release one day after it is out, when Homebrew and Arch have it too.
- The message appears only on a terminal, never in scripts.
- To turn it off, run `birdcp service install -no-update-check`.

## Agent skill

`birdcp skill install` writes the [skill](../skills/birdcp/SKILL.md) to `~/.agents/skills`, which many agents read, and to `~/.claude/skills` when you use Claude Code. For another directory, add `-path <dir>`.

Run it again after you update birdcp. It asks for `-f` before it replaces a different text.

## Problems

| You see                                                                        | What to do                                                                                      |
| ------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------- |
| `none of your devices is "desktop"`                                            | Run `birdcp login` on this device                                                               |
| `the other device does not know this one`                                      | Run `birdcp login` on the **other** device                                                      |
| `birdcp is not running on the other device`                                    | Run `birdcp service install` there                                                              |
| `the other device does not answer`                                             | Check that it is on, then the [NetBird policy](netbird.md#1-let-the-devices-reach-each-other)   |
| `needs Syncthing to sync folders`                                              | Run the command in the message, on the device it names                                          |
| `the netbird command is not installed or not in PATH`                          | Install NetBird, or use a terminal where `netbird version` works                                |
| `this NetBird server does not offer device sign-in`, or `sign-in discovery` errors | Your server uses its own identity provider. [Pass it to `birdcp login`](netbird.md#your-own-identity-provider) |

The log of the background service is in `journalctl --user -u birdcp` on Linux and `~/Library/Logs/birdcp.log` on macOS.

On Linux, user services stop when you log out. To keep receiving, run `loginctl enable-linger`.
