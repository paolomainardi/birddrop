package send

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"net/http"

	"github.com/paolomainardi/birdcp/internal/clipboard"
	"github.com/paolomainardi/birdcp/internal/receive"
)

// Clipboard puts content on the clipboard of the other device.
func (c *Client) Clipboard(ctx context.Context, content clipboard.Content) (receive.ClipboardReply, error) {
	var reply receive.ClipboardReply
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/clipboard", bytes.NewReader(content.Data))
	if err != nil {
		return reply, err
	}
	sum := sha256.Sum256(content.Data)
	req.Header.Set("Content-Type", content.Type)
	req.Header.Set("Content-Digest", receive.FormatDigest(sum[:]))
	// Wait for the answer first, so nothing leaves for a device that refuses.
	req.Header.Set("Expect", "100-continue")
	err = c.exchange(req, &reply)
	if lost(err) {
		return reply, errors.New("the connection was lost, try again")
	}
	if refused, ok := errors.AsType[*answerError](err); ok {
		switch refused.code {
		case http.StatusLocked:
			err = errors.New("the other device does not accept a clipboard: run `birdcp service install` there, without `-no-clipboard`")
		case http.StatusRequestEntityTooLarge:
			err = errors.New("the clipboard is larger than the other device accepts")
		case http.StatusServiceUnavailable:
			err = errBusy
		}
	}
	return reply, err
}
