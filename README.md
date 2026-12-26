<p align="center"><img src="assets/logo.svg" width="112" alt="birdcp logo: a bird followed by a colon"></p>

<h1 align="center">birdcp</h1>

<p align="center"><strong>Send files and sync folders between your own <a href="https://netbird.io">NetBird</a> devices.</strong><br>No SSH, no cloud, nothing in between.</p>

<p align="center">
  <a href="https://github.com/paolomainardi/birdcp/releases/latest"><img src="https://img.shields.io/github/v/release/paolomainardi/birdcp" alt="Latest release"></a>
  <a href="https://github.com/paolomainardi/birdcp/actions/workflows/ci.yml"><img src="https://github.com/paolomainardi/birdcp/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI status"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue" alt="License: Apache 2.0"></a>
</p>

<p align="center">
  <a href="#get-started">Get started</a> ·
  <a href="#send-files">Send files</a> ·
  <a href="#send-the-clipboard">Clipboard</a> ·
  <a href="#sync-a-folder">Sync a folder</a> ·
  <a href="#send-with-a-right-click">Right-click</a> ·
  <a href="#use-it-from-an-ai-agent">AI agents</a><br>
  <a href="#birdcp-scp-or-rsync">Compared with scp and rsync</a> ·
  <a href="#security">Security</a> ·
  <a href="#fix-a-problem">Problems</a> ·
  <a href="#more-documentation">All the docs</a>
</p>

<p align="center"><img src="demo/demo.gif" width="760" alt="Two terminals, macbook and desktop. The macbook copies a folder of photos to the desktop, then asks it to sync the notes folder. The desktop accepts and writes a file in it, and the macbook reads the same file."></p>

```sh
birdcp photo.png desktop:        # send a file
birdcp clip desktop:             # send what you just copied
birdcp sync ~/notes desktop:     # keep a folder the same on both
```

- **Only your devices.** Nobody else can send you files, not even colleagues on the same network.
- **Folders in sync.** Edit on either device, and the change appears on the other within seconds. A device that was off catches up later.
- **Nothing is replaced.** A copy never overwrites a file, and a large one continues after an interruption.
- **Fast.** `1,000` small files take `1.2 s`, and `92 s` with `scp`.
- **Works where you are.** Use the terminal, a right-click in the file manager, or your AI agent.

> [!NOTE]
> birdcp is experimental. Commands and the protocol can change between versions.

## Get started

You need two devices with Linux or macOS, both connected to NetBird with **the same account**. If your company manages the network, [send them this page](docs/netbird.md) first.

<a name="install"></a>

**1. Install birdcp** on each device, with [Homebrew](https://brew.sh):

```sh
brew install paolomainardi/tap/birdcp
```

There are [other ways to install it](docs/reference.md#install-without-homebrew).

**2. Set it up** on each device:

```sh
birdcp login             # finds your devices
birdcp service install   # receives files in the background
```

**3. Send something:**

```sh
birdcp status              # says whether this device is ready
birdcp devices             # shows the others
birdcp photo.png desktop:
```

When you add a device later, run `birdcp login` again on the others.

## Send files

Write the files first, then the device with a `:`, as with `scp`.

```sh
birdcp report.pdf notes.txt desktop:   # several files
birdcp -r photos desktop:              # a folder
birdcp photo.png desk:                 # part of the name is enough
birdcp report.pdf desktop: laptop:     # several devices
birdcp report.pdf all:                 # every other device that is ready
pg_dump db | birdcp - desktop:db.sql   # the output of a command
```

Files land in `~/Downloads/birdcp`, and a notification says so. A second `notes.pdf` becomes `notes (1).pdf`. `birdcp history` shows what arrived and from which device.

If a copy stops halfway, run it again. A file over 1 MB continues from where it stopped.

## Send the clipboard

Copy some text or take a screenshot, then:

```sh
birdcp clip desktop:
```

Paste it on the other device. A device without a desktop saves it as a file instead. [More about the clipboard](docs/reference.md#clipboard), and how to turn it off.

## Sync a folder

Ask from one device:

```console
macbook$ birdcp sync ~/notes desktop:
✓ Asked desktop to sync notes    214 files, 1.9 MB
  → on desktop, run birdcp sync accept
```

Accept on the other:

```console
desktop$ birdcp sync accept
 1  notes  from macbook  214 files, 1.9 MB  → ~/notes

Changes and deletions go both ways. Removed files are kept for 30 days.
Sync it? [y/N] y
✓ notes syncs with macbook in ~/notes
```

The folder gets the same path below your home directory as on the other device. To put it somewhere else, name the request and the folder:

```sh
birdcp sync accept notes ~/Documents/work-notes
```

From then on, a change on one device appears on the other within seconds. If a device is off, it catches up later. Run `birdcp sync list` to see how every folder is doing.

> [!IMPORTANT]
> In a folder you accept, the other device can change and delete files. Sync is not a backup.

To leave out files such as `node_modules`, run `birdcp sync ignore ~/project node_modules` first.

[More about sync](docs/sync.md): conflicts, deleted files and how to stop.

## Send with a right-click

Select files, right-click, choose `Send with birdcp` and pick a device.

It works in Finder, Files, Dolphin, Nemo and Thunar. `birdcp service install` adds it, and [the reference](docs/reference.md#the-right-click-menu) says where to find it in each one.

## Use it from an AI agent

```sh
birdcp skill install
```

Then ask your agent to "send this report to my desktop" or "keep my notes in sync with the laptop". The [skill](skills/birdcp/SKILL.md) teaches it the commands, and to ask you before it accepts a folder.

## birdcp, `scp` or `rsync`?

If you already use SSH between your devices, `scp` and `rsync` work well over NetBird too. birdcp is for when you don't want to set that up.

|                               | birdcp         | `scp`       | `rsync`     |
| ----------------------------- | -------------- | ----------- | ----------- |
| Needs on the other device     | birdcp         | SSH server  | SSH server  |
| The sender can run commands   | No             | Usually     | Usually     |
| A file with the same name     | Keeps both     | Replaces it | Replaces it |
| Continues a large file        | Yes            | No          | With an option |
| Syncs in both directions      | Yes            | No          | No          |
| 1 file of 256 MiB             | `4.7 s`        | `5.0 s`     | `4.9 s`     |
| 1,000 files of 4 KiB          | `1.2 s`        | `92.1 s`    | `0.9 s`     |

Choose `rsync` to copy to a server. [How we measured](docs/benchmark.md).

## Security

- **Your devices only.** birdcp asks NetBird which devices are yours, and refuses all the others.
- **No password or token stays behind.** You sign in once, and the token is discarded.
- **Encrypted.** Files travel inside the NetBird tunnel, straight from one device to the other, and never leave through another network.
- **Checked.** A file appears only when its checksum matches.

Once a day, birdcp asks GitHub whether there is a new version. It says nothing about your files or devices, and you can [turn it off](docs/reference.md#updates).

The reasons and the limits are in the design decisions, for [copies](docs/adr/0001-trust-the-users-own-devices.md), for the [clipboard](docs/adr/0003-send-the-clipboard-to-another-device.md) and for [sync](docs/adr/0002-two-way-sync-through-syncthing.md). To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Fix a problem

| You see                                        | What to do                                                       |
| ---------------------------------------------- | ---------------------------------------------------------------- |
| `none of your devices is "desktop"`            | Run `birdcp login` on this device                                |
| `the other device does not know this one`      | Run `birdcp login` on the **other** device                       |
| `birdcp is not running on the other device`    | Run `birdcp service install` there                               |
| `the other device does not answer`             | Check that it is on, then the [NetBird policy](docs/netbird.md#1-let-the-devices-reach-each-other) |
| `needs Syncthing to sync folders`              | Run the command in the message, on the device it names           |

For anything else, see [the log and the other messages](docs/reference.md#problems).

## More documentation

- [Reference](docs/reference.md): every command and option, updates and problems.
- [Sync](docs/sync.md): conflicts, deleted files and requests.
- [Set up NetBird](docs/netbird.md): for whoever manages the network.
- [Contributing](CONTRIBUTING.md) and the [changelog](CHANGELOG.md).

---

birdcp has the [Apache 2.0](LICENSE) license. It is an independent project, not affiliated with, sponsored by or endorsed by NetBird GmbH. NetBird is a name of NetBird GmbH and is used here only to say what birdcp works with.
