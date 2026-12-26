package clipboard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// pbpaste cannot see what a password manager marks, and pbcopy turns text that
// looks like RTF into formatted text. These scripts need no compiled code.
const macTypes = `ObjC.import("AppKit")
const text = "public.utf8-plain-text", png = "public.png", tiff = "public.tiff"
`

// readScript says what is on the clipboard, and writes it to a file. Many
// applications copy an image as TIFF only, so it converts it.
const readScript = macTypes + `function run(argv) {
  const board = $.NSPasteboard.generalPasteboard
  const before = board.changeCount
  const types = ObjC.deepUnwrap(board.types) || []
  if (types.includes("org.nspasteboard.ConcealedType")) return "secret"
  if (types.includes("public.file-url")) return "file"
  const type = [text, png, tiff].find(t => types.includes(t))
  if (!type) return types.length ? "other" : "empty"
  let data = board.dataForType($(type))
  if (board.changeCount != before) return "changed"
  if (type === tiff) {
    const asPNG = 4 // NSBitmapImageFileTypePNG
    data = $.NSBitmapImageRep.imageRepWithData(data).representationUsingTypeProperties(asPNG, $({}))
  }
  if (!data.writeToFileAtomically($(argv[0]), true)) throw new Error("the clipboard could not be read")
  return type === text ? "text" : "image"
}`

const writeScript = macTypes + `function run(argv) {
  const data = $.NSData.dataWithContentsOfFile($(argv[0]))
  const board = $.NSPasteboard.generalPasteboard
  board.clearContents
  if (!board.setDataForType(data, $(argv[1] === "image" ? png : text))) throw new Error("the clipboard refused the content")
}`

func osascript(ctx context.Context, script string, args ...string) (string, error) {
	out, err := call{output: true}.run(ctx, "osascript", append([]string{"-l", "JavaScript", "-e", script, "--"}, args...)...)
	return strings.TrimSpace(string(out)), err
}

// withFile gives use a path in a directory that only this user can enter.
func withFile(use func(path string) error) error {
	dir, err := os.MkdirTemp("", "birdcp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	return use(filepath.Join(dir, "clipboard"))
}

func readMac(ctx context.Context) (Content, error) {
	c := Content{Type: Text}
	err := withFile(func(path string) error {
		what, err := osascript(ctx, readScript, path)
		if err != nil {
			return err
		}
		switch what {
		case "text":
		case "image":
			c.Type = PNG
		case "secret":
			return ErrSecret
		case "file":
			return ErrFile
		case "empty":
			return ErrEmpty
		case "changed":
			return errors.New("the clipboard changed at the same moment, try again")
		default:
			return ErrOther
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if info.Size() > MaxSize {
			return ErrLarge
		}
		c.Data, err = os.ReadFile(path)
		return err
	})
	return c, err
}

func writeMac(ctx context.Context, c Content) error {
	return withFile(func(path string) error {
		if err := os.WriteFile(path, c.Data, 0o600); err != nil {
			return err
		}
		_, err := osascript(ctx, writeScript, path, c.Kind())
		return err
	})
}
