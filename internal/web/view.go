package web

import (
	"html/template"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/inventory"
)

var templateFuncs = template.FuncMap{
	"money": inventory.FormatMoney,
	"num":   inventory.GroupThousands,
	"num32": func(n int32) string { return inventory.GroupThousands(int64(n)) },
	"signed": func(n int32) string {
		if n > 0 {
			return "+" + inventory.GroupThousands(int64(n))
		}
		return inventory.GroupThousands(int64(n))
	},
	"isLow": inventory.IsLow,
	"datetime": func(t time.Time) string {
		return t.UTC().Format("2 Jan 2006 15:04 UTC")
	},
	"iso": func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
}

// readableOn picks near-black or white text for a hex background, whichever has more contrast
// (WCAG relative luminance).
func readableOn(hex string) string {
	hex = strings.TrimPrefix(hex, "#")
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	v, err := strconv.ParseUint(hex, 16, 32)
	if err != nil || len(hex) != 6 {
		return "#0b1220"
	}
	ch := func(shift uint) float64 {
		c := float64((v>>shift)&0xff) / 255
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	l := 0.2126*ch(16) + 0.7152*ch(8) + 0.0722*ch(0)
	const darkL = 0.0069 // luminance of #0b1220
	if (l+0.05)/(darkL+0.05) >= 1.05/(l+0.05) {
		return "#0b1220"
	}
	return "#ffffff"
}
