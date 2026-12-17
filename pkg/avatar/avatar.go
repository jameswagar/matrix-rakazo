// Package avatar renders Rakazo agent pictures.
//
// Rakazo's avatar value is either an uploaded data image or a colored mascot.
// No renderer endpoint exists, so this package reproduces the frontend's
// canonical geometry and rasterizes it. It is a port of the renderer in
// FuturePresentLabs/rakazo-drawbridge (src/avatar.rs), which was adapted from
// Rakazo's packages/core/src/avatar-shape.ts and packages/ui-web/src/bot-avatar.tsx
// (Apache-2.0); see NOTICE.
package avatar

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"math"
	"strconv"
	"strings"

	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
)

//go:embed assets/avatar-shapes.json
var shapesJSON []byte

type paletteEntry struct {
	Hex      string `json:"hex"`
	Light    string `json:"light"`
	Dark     string `json:"dark"`
	EyeColor string `json:"eyeColor"`
}

type shapes struct {
	Keys    []string          `json:"keys"`
	Paths   map[string]string `json:"paths"`
	ViewBox string            `json:"viewBox"`
	Center  float64           `json:"center"`
	Palette []paletteEntry    `json:"palette"`
}

var assets = func() shapes {
	var s shapes
	if err := json.Unmarshal(shapesJSON, &s); err != nil {
		panic(fmt.Errorf("avatar shapes: %w", err))
	}
	return s
}()

// Image is a rendered or decoded avatar.
type Image struct {
	MIME string
	Data []byte
}

const size = 256

// Render returns the picture for an agent. identity seeds the organic mascot,
// value is the agent's color (or data image), and style is the user's
// avatar style ("organic" or "robot").
func Render(identity, value, style string) (*Image, error) {
	if len(value) > 200_000 {
		return nil, fmt.Errorf("rakazo avatar exceeds its contract limit")
	}
	if strings.HasPrefix(value, "data:") {
		return decodeDataImage(value)
	}
	svg, err := SVG(identity, value, style)
	if err != nil {
		return nil, err
	}
	return rasterize(svg)
}

func decodeDataImage(value string) (*Image, error) {
	prefix, data, ok := strings.Cut(value, ",")
	if !ok {
		return nil, fmt.Errorf("invalid avatar data image")
	}
	mimes := map[string]string{
		"data:image/png;base64":  "image/png",
		"data:image/jpeg;base64": "image/jpeg",
		"data:image/webp;base64": "image/webp",
		"data:image/gif;base64":  "image/gif",
	}
	mime, ok := mimes[prefix]
	if !ok {
		return nil, fmt.Errorf("unsupported avatar image type")
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return nil, fmt.Errorf("invalid avatar base64")
	}
	var valid bool
	switch mime {
	case "image/png":
		valid = bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n"))
	case "image/jpeg":
		valid = bytes.HasPrefix(raw, []byte("\xff\xd8\xff"))
	case "image/gif":
		valid = bytes.HasPrefix(raw, []byte("GIF87a")) || bytes.HasPrefix(raw, []byte("GIF89a"))
	case "image/webp":
		valid = len(raw) >= 12 && bytes.HasPrefix(raw, []byte("RIFF")) && string(raw[8:12]) == "WEBP"
	}
	if !valid {
		return nil, fmt.Errorf("avatar bytes do not match declared image type")
	}
	return &Image{MIME: mime, Data: raw}, nil
}

func validColor(c string) bool {
	if (len(c) != 4 && len(c) != 7) || c[0] != '#' {
		return false
	}
	for _, b := range []byte(c[1:]) {
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F') {
			return false
		}
	}
	return true
}

// SVG builds the mascot's SVG document. Exposed for tests.
func SVG(identity, value, style string) (string, error) {
	color, shape, hasShape := strings.Cut(value, "::shape_")
	if color == "" {
		color = "#8B5CF6"
	}
	if !validColor(color) {
		return "", fmt.Errorf("invalid mascot color")
	}
	seed := IdentitySeed(identity)
	hex := strings.TrimPrefix(color, "#")
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	rgb, _ := strconv.ParseUint(hex, 16, 32)
	red, green, blue := uint32(rgb>>16)&255, uint32(rgb>>8)&255, uint32(rgb)&255
	darkDefault := fmt.Sprintf("#%02x%02x%02x",
		uint8(math.Floor(float64(red)*0.8)), uint8(math.Floor(float64(green)*0.8)), uint8(math.Floor(float64(blue)*0.8)))
	var palette *paletteEntry
	for i := range assets.Palette {
		if strings.EqualFold(assets.Palette[i].Hex, color) {
			palette = &assets.Palette[i]
			break
		}
	}
	light, dark := color, darkDefault
	eye := "#FFFFFF"
	if red*299+green*587+blue*114 > 180_000 {
		eye = "#141414"
	}
	if palette != nil {
		if palette.Light != "" {
			light = palette.Light
		}
		if palette.Dark != "" {
			dark = palette.Dark
		}
		if palette.EyeColor != "" {
			eye = palette.EyeColor
		}
	}
	var viewBox, body string
	switch {
	case hasShape:
		index, err := strconv.ParseUint(shape, 10, 64)
		if err != nil {
			return "", fmt.Errorf("invalid avatar shape index")
		}
		if len(assets.Keys) < 8 {
			return "", fmt.Errorf("missing avatar shape key")
		}
		key := assets.Keys[index%8]
		path, ok := assets.Paths[key]
		if !ok {
			return "", fmt.Errorf("missing avatar shape")
		}
		left, right, y := num(assets.Center-29), num(assets.Center+29), num(assets.Center-8)
		viewBox = assets.ViewBox
		body = fmt.Sprintf(`<defs><linearGradient id="ink" x2="100%%" y2="100%%"><stop stop-color="%s"/><stop offset="1" stop-color="%s"/></linearGradient></defs><path d="%s" fill="url(#ink)"/><g fill="%s"><ellipse cx="%s" cy="%s" rx="10" ry="7"/><ellipse cx="%s" cy="%s" rx="10" ry="7"/></g>`,
			light, dark, path, eye, left, y, right, y)
	case style == "organic":
		rotation := int(seed%9) - 4
		viewBox = "-60 -60 120 120"
		body = fmt.Sprintf(`<path d="%s" fill="%s"/><g transform="rotate(%d)" fill="#0B0C0E"><rect x="-14" y="-12" width="7" height="24" rx="3.5"/><rect x="7" y="-12" width="7" height="24" rx="3.5"/></g>`,
			OrganicPath(seed), color, rotation)
	case style == "robot":
		viewBox = "0 0 100 100"
		body = fmt.Sprintf(`<defs><radialGradient id="body" cx="35%%" cy="26%%" r="80%%"><stop stop-color="%s"/><stop offset=".55" stop-color="%s"/><stop offset="1" stop-color="%s"/></radialGradient><linearGradient id="visor" x2="0" y2="1"><stop stop-color="#101014"/><stop offset="1" stop-color="#030305"/></linearGradient></defs><circle cx="50" cy="50" r="50" fill="url(#body)"/><rect x="16" y="28" width="68" height="44" rx="23" fill="url(#visor)"/><g fill="white"><rect x="31" y="39" width="14" height="22" rx="7"/><rect x="55" y="39" width="14" height="22" rx="7"/></g>`,
			light, color, dark)
	default:
		return "", fmt.Errorf("unknown Rakazo avatar style")
	}
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="%s">%s</svg>`, size, size, viewBox, body), nil
}

func rasterize(svg string) (*Image, error) {
	icon, err := oksvg.ReadIconStream(strings.NewReader(svg), oksvg.StrictErrorMode)
	if err != nil {
		return nil, fmt.Errorf("parse avatar SVG: %w", err)
	}
	icon.SetTarget(0, 0, size, size)
	rgba := image.NewRGBA(image.Rect(0, 0, size, size))
	scanner := rasterx.NewScannerGV(size, size, rgba, rgba.Bounds())
	icon.Draw(rasterx.NewDasher(size, size, scanner), 1)
	var buf bytes.Buffer
	if err = png.Encode(&buf, rgba); err != nil {
		return nil, err
	}
	return &Image{MIME: "image/png", Data: buf.Bytes()}, nil
}

// IdentitySeed is JavaScript's 31-multiplier string hash over UTF-16 units,
// as an absolute value.
func IdentitySeed(identity string) uint32 {
	var h int32
	for _, r := range identity {
		if r >= 0x10000 {
			r -= 0x10000
			h = h*31 + int32(0xD800+(r>>10))
			h = h*31 + int32(0xDC00+(r&0x3FF))
		} else {
			h = h*31 + int32(r)
		}
	}
	if h < 0 {
		return uint32(-int64(h))
	}
	return uint32(h)
}

func num(v float64) string {
	v = math.Floor(v*100+0.5) / 100
	if v == 0 {
		return "0"
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// OrganicPath is the organic mascot outline for a seed.
func OrganicPath(seed uint32) string {
	family := seed % 10
	source, ok := fixedFamilies[family]
	if !ok {
		count := 32
		switch family {
		case 3:
			count = 40
		case 4:
			count = 36
		}
		source = make([][2]float64, count)
		for i := range count {
			angle := float64(i) / float64(count) * 2 * math.Pi
			if family == 5 {
				x, y := math.Cos(angle), math.Sin(angle)
				source[i] = [2]float64{signum(x) * math.Sqrt(math.Abs(x)) * 46, signum(y) * math.Sqrt(math.Abs(y)) * 43}
			} else {
				radius := 43 + math.Cos(angle*6)*7
				if family == 3 {
					radius = 44 + math.Cos(angle*5)*5
				}
				source[i] = [2]float64{math.Cos(angle) * radius, math.Sin(angle) * radius}
			}
		}
	}
	phase := float64(seed%360) * math.Pi / 180
	points := make([][2]float64, len(source))
	for i, p := range source {
		x, y := p[0], p[1]
		points[i] = [2]float64{
			x*(1+math.Sin(phase)*0.035) + y*math.Sin(phase*1.7)*0.025,
			y * (1 + math.Cos(phase)*0.025),
		}
	}
	rounds := 2
	if family >= 3 && family <= 5 {
		rounds = 1
	}
	for range rounds {
		next := make([][2]float64, 0, len(points)*2)
		for i := range points {
			x, y := points[i][0], points[i][1]
			nx, ny := points[(i+1)%len(points)][0], points[(i+1)%len(points)][1]
			next = append(next,
				[2]float64{x*0.75 + nx*0.25, y*0.75 + ny*0.25},
				[2]float64{x*0.25 + nx*0.75, y*0.25 + ny*0.75})
		}
		points = next
	}
	var b strings.Builder
	fmt.Fprintf(&b, "M%s %s", num(points[0][0]), num(points[0][1]))
	n := len(points)
	for i := range n {
		before, current, next, after := points[(i+n-1)%n], points[i], points[(i+1)%n], points[(i+2)%n]
		fmt.Fprintf(&b, "C%s %s %s %s %s %s",
			num(current[0]+(next[0]-before[0])/6), num(current[1]+(next[1]-before[1])/6),
			num(next[0]-(after[0]-current[0])/6), num(next[1]-(after[1]-current[1])/6),
			num(next[0]), num(next[1]))
	}
	b.WriteString("Z")
	return b.String()
}

// signum matches Rust's f64::signum: +1 for +0.0, -1 for -0.0.
func signum(v float64) float64 {
	if math.Signbit(v) {
		return -1
	}
	return 1
}
