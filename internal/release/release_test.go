package release

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"strings"
	"testing"
)

func TestReleaseSelection(t *testing.T) {
	list := []info{{"v1.2.0", false, false}, {"v1.10.0-rc.10", false, true}, {"v1.10.0-rc.2", false, true}, {"v1.11.0", true, false}, {"v1.12.0", false, true}, {"v1.10.1-rc.1", false, false}, {"v3.0.1/evil", false, false}}
	for _, tc := range []struct {
		current string
		beta    bool
		want    string
	}{
		{"v1.1.0", false, "v1.2.0"}, {"v1.2.0", false, ""}, {"v1.12.0", true, ""}, {"dev", true, ""}, {"v1.2.0-rc.1", false, "v1.2.0"}, {"v1.1.0", true, "v1.12.0"},
	} {
		if got := next(list, tc.current, tc.beta); got != tc.want {
			t.Fatalf("selected %q", got)
		}
	}
	if next(list[:3], "v1.10.0-rc.9", true) != "v1.10.0-rc.10" {
		t.Fatal("RC ordering")
	}
}

func TestReleaseSignature(t *testing.T) {
	if _, err := signingKey(); err != nil {
		t.Fatal(err)
	}
	pub, priv, _ := ed25519.GenerateKey(nil)
	tag := "v1.2.0"
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	f, _ := z.Create("murilinho")
	f.Write([]byte("good"))
	z.Close()
	data := buf.Bytes()
	sig := ed25519.Sign(priv, signedArchive(tag, data))
	if b, err := verified(tag, data, sig, pub); err != nil || string(b) != "good" {
		t.Fatal(err)
	}
	if _, err := verified("v1.2.1", data, sig, pub); err == nil {
		t.Fatal("wrong tag")
	}
	data[0] ^= 1
	if _, err := verified(tag, data, sig, pub); err == nil {
		t.Fatal("tampered")
	}
	if _, err := ReadLimited(strings.NewReader("123"), 2); err == nil {
		t.Fatal("oversized")
	}
}
