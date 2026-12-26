# Changelog

This file follows [Keep a Changelog](https://keepachangelog.com/en/2.0.0/), and versions follow [Semantic Versioning](https://semver.org).

## [Unreleased]

### Added

- `birdcp sync ignore <folder> <pattern>...` leaves files such as `node_modules` out of a synced folder, on every device.
- `birdcp clip <device>:` puts the text or image on this clipboard on the clipboard of another device. `-no-clipboard` on `birdcp service install` refuses it.
- `birdcp history` shows what this device received, when and from which device.
- `birdcp report.pdf desktop: laptop:` sends to several devices, and `all:` to every other device that is ready.
- `pg_dump db | birdcp - desktop:db.sql` sends the output of a command.
- `birdcp sync restore` lists the synced files that were changed or deleted, and brings back the version you choose.

### Changed

- A file whose name ends in `:` needs `./` in front when it comes just before the device.
- A file called `-`, `clip` or `history` needs `./` in front.

## [0.5.0] - 2026-12-26

### Added

- `birdcp sync list` shows the folders in sync, the requests and the problems, like `birdcp sync` without arguments.

## [0.4.0] - 2026-12-26

### Changed

- On macOS, notifications have the name and the icon of birdcp, and a click shows the file in Finder. macOS asks once to allow them, after `birdcp service install`.
- A folder is announced once, when it is complete, with the number of files.

### Security

- Copies use only the network interface of NetBird, also when the routes of the system change.

## [0.3.0] - 2026-12-26

### Added

- `birdcp sync <folder> <device>:` keeps a folder the same on two devices, in both directions, after you accept it on the other one with `birdcp sync accept`. It needs [Syncthing](https://syncthing.net) on both devices.
- `birdcp status` says whether this device is signed in and ready, and what to do when it is not.

### Changed

- `birdcp login` says when you are already signed in, and what happens when you stop it.

### Fixed

- Progress lines no longer repeat in a narrow terminal.

## [0.2.0] - 2026-12-26

### Added

- `Send with birdcp` in the right-click menu of Finder, Files, Dolphin, Nemo and Thunar. `birdcp service install` adds it, and `-no-menu` leaves it out.

## [0.1.3] - 2026-12-26

### Added

- birdcp tells you when a new version is available and how to get it. `birdcp service install -no-update-check` turns it off.

### Fixed

- `birdcp service install` stops with an error when it cannot find the `netbird` command, instead of reporting success.

## [0.1.2] - 2026-12-25

### Changed

- Folders with many small files copy up to three times faster.
- A copy waits and tries again when the other device is busy with other copies.

## [0.1.1] - 2026-12-25

### Added

- `brew install paolomainardi/tap/birdcp` installs birdcp on macOS and Linux.

### Fixed

- A copy to a device that is off says so, instead of showing a network error.
- The background service still starts after a package manager upgrades birdcp.

## [0.1.0] - 2026-12-25

### Added

- `birdcp login` signs in to NetBird and saves the list of your own devices.
- `birdcp devices` lists your devices.
- `birdcp <file>... <device>:` copies files, or folders with `-r`, to one of your devices.
- A file of 1 MiB or more that is interrupted continues where it stopped when it is copied again.
- `birdcp receive` receives files from your own devices.
- `birdcp service` runs the receiver in the background on Linux and macOS.
- `birdcp completion` prints the completion script for bash, fish and zsh.
- `birdcp skill` prints a skill that teaches AI coding agents to use birdcp, and `birdcp skill install` installs it.

[Unreleased]: https://github.com/paolomainardi/birdcp/compare/v0.5.0...HEAD
[0.5.0]: https://github.com/paolomainardi/birdcp/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/paolomainardi/birdcp/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/paolomainardi/birdcp/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/paolomainardi/birdcp/compare/v0.1.3...v0.2.0
[0.1.3]: https://github.com/paolomainardi/birdcp/compare/v0.1.2...v0.1.3
[0.1.2]: https://github.com/paolomainardi/birdcp/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/paolomainardi/birdcp/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/paolomainardi/birdcp/releases/tag/v0.1.0
