package cli

import (
	"errors"
	"os"
	"strings"

	qrcode "github.com/skip2/go-qrcode"
)

func renderTerminalQR(target string) (string, error) {
	if strings.TrimSpace(target) == "" {
		return "", errors.New("empty QR payload")
	}
	q, err := qrcode.New(target, qrcode.Medium)
	if err != nil {
		return "", err
	}
	bitmap := q.Bitmap()
	var out strings.Builder
	for y := 0; y < len(bitmap); y += 2 {
		top := bitmap[y]
		var bot []bool
		if y+1 < len(bitmap) {
			bot = bitmap[y+1]
		}
		for x := 0; x < len(top); x++ {
			tDark := top[x]
			bDark := false
			if bot != nil && x < len(bot) {
				bDark = bot[x]
			}
			switch {
			case !tDark && !bDark:
				out.WriteRune('█')
			case tDark && bDark:
				out.WriteRune(' ')
			case !tDark && bDark:
				out.WriteRune('▀')
			default:
				out.WriteRune('▄')
			}
		}
		out.WriteByte('\n')
	}
	return out.String(), nil
}

func writeQRPNG(path, target string) error {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(target) == "" {
		return errors.New("invalid QR file path or payload")
	}
	png, err := qrcode.Encode(target, qrcode.Medium, 256)
	if err != nil {
		return errors.New("cannot generate QR PNG")
	}
	if err := os.WriteFile(path, png, 0o600); err != nil {
		return errors.New("cannot write QR PNG file")
	}
	return nil
}
