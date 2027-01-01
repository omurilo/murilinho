// Package release knows the published versions: which is the newest, how to
// download a file and how to check who made it.
package release

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"time"
)

// Version is filled by scripts/package.sh.
var Version = "dev"

const Page = "https://github.com/omurilo/murilinho/releases/"

// archiveName is the package of this system. Each one has its own signature,
// and the signed text names the package, so one cannot pass for another.
var archiveName = "murilinho-" + runtime.GOOS + "-" + runtime.GOARCH + ".zip"

// Platforms are the systems each release has a package for.
var Platforms = []string{"darwin/arm64", "darwin/amd64", "linux/amd64", "linux/arm64"}

var Pattern = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(?:-rc\.([1-9][0-9]{0,8}))?$`)

type info struct {
	Tag        string `json:"tag_name"`
	Draft      bool
	Prerelease bool
}

func order(tag string) []int {
	m := Pattern.FindStringSubmatch(tag)
	if m == nil {
		return nil
	}
	n := make([]int, 4)
	for i, s := range m[1:] {
		n[i], _ = strconv.Atoi(s)
	}
	if n[3] == 0 {
		n[3] = 1000000000
	}
	return n
}
func next(list []info, current string, beta bool) string {
	best := order(current)
	if best == nil {
		return ""
	}
	var tag string
	for _, r := range list {
		n := order(r.Tag)
		if r.Draft || n == nil || (!beta && (r.Prerelease || n[3] != 1000000000)) {
			continue
		}
		if slices.Compare(n, best) > 0 {
			tag, best = r.Tag, n
		}
	}
	return tag
}
func fetch(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	client := http.Client{Timeout: 90 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 4 || r.URL.Scheme != "https" || !slices.Contains([]string{"github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com", "api.github.com"}, r.URL.Host) {
			return errors.New("destino inválido")
		}
		return nil
	}}
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("falha ao consultar GitHub")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub respondeu HTTP %d", res.StatusCode)
	}
	return ReadLimited(res.Body, limit)
}

// ReadLimited refuses more than limit bytes.
func ReadLimited(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, errors.New("arquivo incompleto ou grande demais")
	}
	return b, nil
}

// Check returns the tag to update to, or nothing.
func Check(ctx context.Context, beta bool) (string, error) {
	data, err := fetch(ctx, "https://api.github.com/repos/omurilo/murilinho/releases?per_page=100", 8<<20)
	if err != nil {
		return "", err
	}
	var list []info
	if json.Unmarshal(data, &list) != nil {
		return "", errors.New("lista de releases inválida")
	}
	return next(list, Version, beta), nil
}
func signingKey() (ed25519.PublicKey, error) {
	der, err := base64.StdEncoding.DecodeString(publicKey)
	if err != nil {
		return nil, err
	}
	k, err := x509.ParsePKIXPublicKey(der)
	key, ok := k.(ed25519.PublicKey)
	if err != nil || !ok {
		return nil, errors.New("chave de distribuição inválida")
	}
	return key, nil
}
func signedArchive(tag string, data []byte) []byte { return signedName(tag, archiveName, data) }
func signedName(tag, name string, data []byte) []byte {
	return fmt.Appendf(nil, "%s\n%s\n%x\n", tag, name, sha256.Sum256(data))
}

// Download fetches a file of a release and checks who made it.
func Download(ctx context.Context, tag, name string, limit int64) ([]byte, error) {
	key, err := signingKey()
	if err != nil {
		return nil, err
	}
	url := Page + "download/" + tag + "/" + name
	sig, err := fetch(ctx, url+".sig", ed25519.SignatureSize)
	if err != nil {
		return nil, err
	}
	data, err := fetch(ctx, url, limit)
	if err != nil {
		return nil, err
	}
	if !Pattern.MatchString(tag) || !ed25519.Verify(key, signedName(tag, name, data), sig) {
		return nil, errors.New("assinatura inválida")
	}
	return data, nil
}
func verified(tag string, data, sig []byte, key ed25519.PublicKey) ([]byte, error) {
	if !Pattern.MatchString(tag) || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, signedArchive(tag, data), sig) {
		return nil, errors.New("assinatura inválida")
	}
	return unpack(data)
}

func unpack(data []byte) ([]byte, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	var bin []byte
	for _, f := range z.File {
		if f.Name != "murilinho" {
			continue
		}
		if bin != nil || !f.Mode().IsRegular() {
			return nil, errors.New("executável inválido")
		}
		src, err := f.Open()
		if err != nil {
			return nil, err
		}
		bin, err = ReadLimited(src, 96<<20)
		src.Close()
		if err != nil {
			return nil, err
		}
	}
	if len(bin) == 0 {
		return nil, errors.New("executável ausente")
	}
	return bin, nil
}

// Binary fetches the program of a version for this system.
func Binary(ctx context.Context, tag string) ([]byte, error) {
	data, err := Download(ctx, tag, archiveName, 48<<20)
	if err != nil {
		return nil, err
	}
	return unpack(data)
}
