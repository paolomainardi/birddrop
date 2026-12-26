package clipboard

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"os"
	"os/exec"
	"testing"
)

// TestRealMac uses the real clipboard, so it runs only on the machines of
// GitHub, never on the Mac of a person.
func TestRealMac(t *testing.T) {
	if os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("it would replace your clipboard")
	}
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Content{{Text, []byte("caffè ☕\n")}, {Text, []byte(`{\rtf1 plain}`)}, {PNG, picture.Bytes()}} {
		if err := Write(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		got, err := Read(t.Context())
		if err != nil || got.Type != c.Type || !bytes.Equal(got.Data, c.Data) {
			t.Errorf("%s: %q, %v", c.Type, got.Data, err)
		}
	}
	// What other applications copy.
	set := func(script string) {
		t.Helper()
		script = `ObjC.import("AppKit"); const b = $.NSPasteboard.generalPasteboard; ` + script
		if out, err := exec.Command("osascript", "-l", "JavaScript", "-e", script).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	set(`const d = $.NSBitmapImageRep.imageRepWithData(b.dataForType("public.png")).TIFFRepresentation; b.clearContents; b.setDataForType(d, "public.tiff")`)
	if got, err := Read(t.Context()); err != nil || got.Type != PNG {
		t.Errorf("TIFF: %s, %v", got.Type, err)
	} else if size, err := png.DecodeConfig(bytes.NewReader(got.Data)); err != nil || size.Width != 3 || size.Height != 2 {
		t.Errorf("TIFF: %+v, %v", size, err)
	}
	for want, script := range map[error]string{
		ErrSecret: `b.clearContents; b.setStringForType("x", "public.utf8-plain-text"); b.setStringForType("", "org.nspasteboard.ConcealedType")`,
		ErrFile:   `b.clearContents; b.setStringForType("file:///etc/hosts", "public.file-url")`,
		ErrEmpty:  `b.clearContents`,
	} {
		set(script)
		if _, err := Read(t.Context()); !errors.Is(err, want) {
			t.Errorf("err = %v, want %v", err, want)
		}
	}
}
