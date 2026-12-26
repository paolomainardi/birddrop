---
title: 3. Send the clipboard to another device
description: >-
  Another of the user's own devices can replace the clipboard without a
  confirmation. A device sends its clipboard only when the user asks, and a
  receiver can refuse with -no-clipboard.
status: accepted
date: 2026-12-26
---

# 3. Send the clipboard to another device

Date: 2026-12-26

## Status

Accepted

## Context

People often move a sentence, a link or a screenshot between their devices. With files only, they have to save it, send it and open it on the other side.

The clipboard differs from the inbox in two ways. It has a single place, so new content replaces what was there, while a received file never replaces another one. What is on it also goes wherever the user pastes next, which can be a terminal.

The clipboard often holds private content, such as passwords. Other programs and people can see what a notification or a log shows.

A receiver runs in the background. It can start before the desktop session, stay after it ends, or run on a device that has no desktop.

## Decision

`birdcp clip <device>:` sends the clipboard once, when the user runs it. Clipboards are not kept in sync, and no device can read the clipboard of another one.

The receiver replaces its clipboard without asking. It accepts the request only from the user's own devices, under the rules of [ADR 1](0001-trust-the-users-own-devices.md). A question on the receiving device would take longer than the copy it saves, and the sender is a device the user already trusts to deliver files. A notification names the device it came from.

`-no-clipboard` on `birdcp receive` and `birdcp service install` turns this off. The sender then learns that the other device does not accept a clipboard.

Only UTF-8 text and PNG images travel, up to 32 MB, with the same checksum as files. Formatted text and other formats are refused, because the program that reads them on the other side interprets them.

birdcp uses the clipboard tools of the system. Content reaches them through standard input or a private temporary file, never through arguments. When there is no session or no tool, the receiver saves the content in the inbox as a new file and the sender says why.

The content never appears in a notification, the log or the history. birdcp refuses to send a clipboard that a password manager marked as secret.

## Consequences

- The earlier clipboard of the receiving device is lost, unless a clipboard manager keeps it.
- A compromised device of the user can change what the next paste inserts on the others, at any moment. Text pasted into a terminal can run a command. A user who does not accept this turns the feature off.
- The feature is on after an update of birdcp, also for services installed before it existed.
- Not every password manager marks its content, so a password can still be sent when the user runs the command.
- On Linux, `wl-copy` or `xclip` has to stay running for as long as its content is on the clipboard. birdcp starts it outside its own service, so a restart of the service does not empty the clipboard.
- On Linux, the receiver depends on systemd knowing the display of the session. Desktops that do not tell it get a file.
