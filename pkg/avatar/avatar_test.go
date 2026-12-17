package avatar

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image/png"
	"strings"
	"testing"
)

//go:embed assets/avatar-vectors.json
var vectorsJSON []byte

// The vectors are the canonical outputs of Rakazo's frontend geometry, shared
// with the Rust bridge. A mismatch means the mascot would differ from Rakazo.
func TestMascotGeometryMatchesCanonicalVectors(t *testing.T) {
	var vectors struct {
		Paths []struct {
			Seed   uint32 `json:"seed"`
			SHA256 string `json:"sha256"`
		} `json:"paths"`
		Identities []struct {
			Identity string `json:"identity"`
			Seed     uint32 `json:"seed"`
		} `json:"identities"`
	}
	if err := json.Unmarshal(vectorsJSON, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors.Paths) == 0 || len(vectors.Identities) == 0 {
		t.Fatal("no vectors loaded")
	}
	for _, v := range vectors.Paths {
		sum := sha256.Sum256([]byte(OrganicPath(v.Seed)))
		if got := hex.EncodeToString(sum[:]); got != v.SHA256 {
			t.Errorf("seed %d: path hash %s, want %s", v.Seed, got, v.SHA256)
		}
	}
	for _, v := range vectors.Identities {
		if got := IdentitySeed(v.Identity); got != v.Seed {
			t.Errorf("identity %q: seed %d, want %d", v.Identity, got, v.Seed)
		}
	}
}

func TestGeneratedAvatarsArePNGsAndIdentitySpecific(t *testing.T) {
	first, err := Render("alfred", "#3EC5A8", "organic")
	if err != nil {
		t.Fatal(err)
	}
	if first.MIME != "image/png" {
		t.Fatalf("mime %s", first.MIME)
	}
	img, err := png.Decode(bytes.NewReader(first.Data))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 256 || img.Bounds().Dy() != 256 {
		t.Fatalf("size %v", img.Bounds())
	}
	// The mascot must actually be drawn: the center holds the body color.
	_, _, _, a := img.At(128, 60).RGBA()
	if a == 0 {
		t.Fatal("avatar body was not rasterized")
	}
	again, _ := Render("alfred", "#3EC5A8", "organic")
	if !bytes.Equal(first.Data, again.Data) {
		t.Fatal("rendering is not deterministic")
	}
	other, _ := Render("other", "#3EC5A8", "organic")
	if bytes.Equal(first.Data, other.Data) {
		t.Fatal("different identities rendered identically")
	}
	for i := uint32(0); i < 10; i++ {
		if !strings.HasSuffix(OrganicPath(i), "Z") {
			t.Fatalf("path %d not closed", i)
		}
	}
	if _, err = Render("robot", "#F2622A", "robot"); err != nil {
		t.Fatal(err)
	}
	for i := range 8 {
		if _, err = Render("shape", fmt.Sprintf("#D9508A::shape_%d", i), "organic"); err != nil {
			t.Fatalf("shape %d: %v", i, err)
		}
	}
}

func TestUploadedImagesArePreservedAndUnsafeValuesRejected(t *testing.T) {
	image, err := Render("alfred", "#3EC5A8", "organic")
	if err != nil {
		t.Fatal(err)
	}
	value := "data:image/png;base64," + base64.StdEncoding.EncodeToString(image.Data)
	got, err := Render("unused", value, "robot")
	if err != nil || !bytes.Equal(got.Data, image.Data) {
		t.Fatalf("uploaded image not preserved: %v", err)
	}
	for _, invalid := range []string{
		"https://example.com/avatar.png",
		"data:image/svg+xml;base64,PHN2Zz4=",
		"data:image/png;base64,aGVsbG8=",
		`#ff0000"><script>`,
		strings.Repeat("a", 200_001),
	} {
		if _, err = Render("agent", invalid, "organic"); err == nil {
			t.Errorf("accepted %q", invalid[:min(len(invalid), 40)])
		}
	}
}
