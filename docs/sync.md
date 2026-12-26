# Sync a folder

`birdcp sync` keeps a folder the same on two of your devices, in both directions. [The README](../README.md#sync-a-folder) shows how to start.

| Command                                    | What it does                                                    |
| ------------------------------------------ | --------------------------------------------------------------- |
| `birdcp sync list`                         | Shows the folders in sync, the requests and what needs you      |
| `birdcp sync <folder> <device>:`           | Asks a device to sync a folder                                  |
| `birdcp sync accept [name] [folder]`       | Accepts a request, in another folder if you give one            |
| `birdcp sync decline <name>`               | Refuses a request                                               |
| `birdcp sync ignore <folder> [pattern]...` | [Leaves files out](#leave-files-out), or shows what is left out |
| `birdcp sync restore [file]`               | [Brings back an old version](#bring-back-an-old-version) of a file |
| `birdcp sync stop <folder>`                | Stops the sync. The files stay on both devices                  |

## What happens to your files

- **A deleted file** also goes away on the other device. That device keeps it for 30 days.
- **A changed file** replaces the old one. The device that receives the change keeps the last five versions, for 30 days.
- **A file changed on both devices** stays in both versions. One gets `sync-conflict` in its name.
- **Files that are already there** when you accept are mixed with the new ones only after you say yes.

Sync is not a backup: when you delete or change a file yourself, your own device keeps no copy.

## Bring back an old version

`birdcp sync restore` lists the files that can come back, the last one changed or deleted first. With a file, it shows the versions and asks which one you want:

```sh
birdcp sync restore                      # what can come back
birdcp sync restore ~/notes/todo.txt     # choose a version of a file, also a deleted one
```

- The version you choose comes back on every device that syncs the folder.
- The file that is there now is kept too, so you can change your mind.
- The old versions are on the device that **received** the change. When they are not on this one, birdcp says where they are and what to run there.
- A folder comes back one file at a time.

The versions are in the hidden `.stversions` folder, inside the synced one.

## Leave files out

```sh
birdcp sync ignore ~/project node_modules '*.log'
birdcp sync ignore ~/project                          # shows the patterns
birdcp sync ignore ~/project -remove '*.log'
```

Do it before the first `birdcp sync ~/project desktop:`, and these files are never offered to the other device. It also works later, from any device that has the folder.

| Pattern           | What it leaves out                                              |
| ----------------- | --------------------------------------------------------------- |
| `node_modules`    | Every file or folder with this name, with everything in it      |
| `/build`          | `build` at the top of the synced folder only                    |
| `*.log`           | Names that end in `.log`. `*` is any text in one name           |
| `draft?`          | `draft1` or `drafts`. `?` is one character                      |
| `/docs/**/old.md` | `old.md` in any folder below `docs`. `**` is any text, with `/` |

**Put quotes around a pattern with `*` or `?`.** Without them, your shell replaces it with the names it finds. birdcp warns you when it sees several of them.

The patterns are in `.birdcpignore`, a text file at the top of the folder. You can edit it: one pattern on each line, and a line that starts with `#` is a comment. The file syncs like the others, so all your devices follow the same patterns, within a few seconds when they are on.

Good to know:

- **Files that are already on a device stay there.** They only stop syncing. Delete them by hand where you don't need them.
- **When you remove a pattern, the files sync again.** One that you deleted on a single device comes back. Two versions of a file both stay, one with `sync-conflict` in its name.
- **A folder deleted on one device** stays on the other when it still has files that are left out. `birdcp sync list` shows it as a problem there, and the first device shows `syncing`, until you delete it on both.
- **It is not the format of `.gitignore`.** `!name`, `[ab]` and `{a,b}` are refused. Write `\[id\].ts` for a name with brackets. `src/gen` also matches in a subfolder, so write `/src/gen` for the top. When you give the command the path of something that exists, it adds the `/` for you.
- **A line that cannot be used** is skipped, and `birdcp sync list` shows it. The other patterns still work.
- **On a Mac**, upper and lower case are the same in a pattern. On Linux they are not.
- **A device with an older birdcp** does not follow the patterns. The devices that do neither send it these files nor take them, but two older devices still exchange them. Update birdcp and run `birdcp service install` there.
- **If you wrote a `.stignore` for Syncthing**, its lines stay and still count, on that device only. birdcp adds its own in a marked block at the top.

## If something is wrong

`birdcp sync list` says what is wrong with each folder, and what to do.

- **A device is off.** It catches up when it is back.
- **A folder is not there**, for example because its disk is not connected. The sync of that folder stops, and nothing is deleted on the other device.
- **Two names differ only in upper and lower case.** `Notes.txt` and `notes.txt` cannot both exist on a Mac. Rename one.
- **macOS asks for access.** The first time you sync a folder in Documents, Desktop or Downloads, your Mac asks whether to allow it. If you refused, allow it in System Settings, under Privacy & Security > Files and Folders.
- **It stays on `connecting`.** The NetBird policy must allow TCP port `44145`. See [Set up NetBird](netbird.md#1-let-the-devices-reach-each-other).

## Three or more devices

You can sync a folder with several devices: ask each of them from the same one. That device passes the changes on, so the others exchange them only while it is on.

## Scripts and agents

No command waits for an answer without a terminal.

```sh
birdcp sync list -json                       # folders, requests and problems
birdcp sync -wait 10m ~/notes desktop:       # ends when the folder is in sync
birdcp sync accept -from macbook notes       # accepts one request
birdcp sync accept -all                      # accepts all of them
birdcp sync restore -json ~/notes/todo.txt   # the versions of a file
birdcp sync restore -version 20261226-101500 ~/notes/todo.txt
birdcp sync restore -latest ~/notes/todo.txt # the version replaced last
birdcp sync ignore -json ~/notes             # what is left out
```

`accept` refuses a folder that already has files. Add `-merge` to mix them.

`-version` takes a `version` from the JSON. It means the same one also when newer versions appear.

## Syncthing

[Syncthing](https://syncthing.net) does the syncing. birdcp runs its own, apart from any you already use, and starts it again if it stops. It connects only to your devices, over NetBird. Its public servers, usage reports and automatic upgrades are off.

Homebrew and the Arch package install it with birdcp. Otherwise, birdcp tells you what to install. It needs version 2 or later.
