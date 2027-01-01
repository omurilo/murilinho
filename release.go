package main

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

var buildVersion = "dev"

const releasePage = "https://github.com/omurilo/murilinho/releases/"

// releaseArchive is the package of this system. Each one has its own signature,
// and the signed text names the package, so one cannot pass for another.
var releaseArchive = "murilinho-" + runtime.GOOS + "-" + runtime.GOARCH + ".zip"

// releasePlatforms are the systems each release has a package for.
var releasePlatforms = []string{"darwin/arm64", "darwin/amd64", "linux/amd64", "linux/arm64"}

// Bump when a profile migration would prevent switching back.
const profileFormat = "profile-1"

var releasePattern = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(?:-rc\.([1-9][0-9]{0,8}))?$`)

type releaseInfo struct {
	Tag        string `json:"tag_name"`
	Draft      bool
	Prerelease bool
}

func releaseOrder(tag string) []int {
	m := releasePattern.FindStringSubmatch(tag)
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
func nextRelease(list []releaseInfo, current string, beta bool) string {
	best := releaseOrder(current)
	if best == nil {
		return ""
	}
	var tag string
	for _, r := range list {
		n := releaseOrder(r.Tag)
		if r.Draft || n == nil || (!beta && (r.Prerelease || n[3] != 1000000000)) {
			continue
		}
		if slices.Compare(n, best) > 0 {
			tag, best = r.Tag, n
		}
	}
	return tag
}
func releaseFetch(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	client := http.Client{Timeout: 90 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 4 || r.URL.Scheme != "https" || !panelIn(r.URL.Host, "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com", "api.github.com") {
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
	return boundedRead(res.Body, limit)
}
func boundedRead(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, errors.New("arquivo incompleto ou grande demais")
	}
	return b, nil
}
func checkRelease(ctx context.Context, beta bool) (string, error) {
	data, err := releaseFetch(ctx, "https://api.github.com/repos/omurilo/murilinho/releases?per_page=100", 8<<20)
	if err != nil {
		return "", err
	}
	var list []releaseInfo
	if json.Unmarshal(data, &list) != nil {
		return "", errors.New("lista de releases inválida")
	}
	return nextRelease(list, buildVersion, beta), nil
}
func signingKey() (ed25519.PublicKey, error) {
	der, err := base64.StdEncoding.DecodeString(releasePublicKey)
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
func signedDigest(tag string, data []byte) []byte { return signedName(tag, releaseArchive, data) }
func signedName(tag, name string, data []byte) []byte {
	return fmt.Appendf(nil, "%s\n%s\n%x\n", tag, name, sha256.Sum256(data))
}

// downloadSigned fetches a file of a release and checks who made it.
func downloadSigned(ctx context.Context, tag, name string, limit int64) ([]byte, error) {
	key, err := signingKey()
	if err != nil {
		return nil, err
	}
	url := releasePage + "download/" + tag + "/" + name
	sig, err := releaseFetch(ctx, url+".sig", ed25519.SignatureSize)
	if err != nil {
		return nil, err
	}
	data, err := releaseFetch(ctx, url, limit)
	if err != nil {
		return nil, err
	}
	if !releasePattern.MatchString(tag) || !ed25519.Verify(key, signedName(tag, name, data), sig) {
		return nil, errors.New("assinatura inválida")
	}
	return data, nil
}
func verifiedBinary(tag string, data, sig []byte, key ed25519.PublicKey) ([]byte, error) {
	if !releasePattern.MatchString(tag) || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, signedDigest(tag, data), sig) {
		return nil, errors.New("assinatura inválida")
	}
	return releasedBinary(data)
}

func releasedBinary(data []byte) ([]byte, error) {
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
		bin, err = boundedRead(src, 96<<20)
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
func downloadBinary(ctx context.Context, tag string) ([]byte, error) {
	data, err := downloadSigned(ctx, tag, releaseArchive, 48<<20)
	if err != nil {
		return nil, err
	}
	return releasedBinary(data)
}
