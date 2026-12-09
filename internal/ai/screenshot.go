package ai

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
)

const MaxScreenshotBytes = 384 << 10

var ErrScreenshot = errors.New("Attach one PNG or JPEG screenshot under 384 KiB, no larger than 4096 pixels on either side.")

// Screenshot is an explicit, ephemeral user attachment, not a URL or a draft asset.
type Screenshot struct {
	MIME, Base64 string
}

func ParseScreenshot(encoded string) (*Screenshot, error) {
	if encoded == "" {
		return nil, nil
	}
	if len(encoded) > base64.StdEncoding.EncodedLen(MaxScreenshotBytes) {
		return nil, ErrScreenshot
	}
	body, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(body) > MaxScreenshotBytes {
		return nil, ErrScreenshot
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil || (format != "png" && format != "jpeg") || cfg.Width < 1 || cfg.Width > 4096 || cfg.Height < 1 || cfg.Height > 4096 {
		return nil, ErrScreenshot
	}
	return &Screenshot{MIME: "image/" + format, Base64: base64.StdEncoding.EncodeToString(body)}, nil
}

// ScreenshotSource is intentionally conservative: compatible endpoints and
// the shared account are not assumed to support image inputs.
func ScreenshotSource(source string) bool { return source == "openai-key" || source == "anthropic-key" }
