package slack

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Slack serves and receives file contents only here. The bot credential must
// never follow a link chosen by whoever sent the message.
var FileURL = func(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host == "files.slack.com" && u.User == nil
}
var transfer = &http.Client{Timeout: 3 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (s Client) FetchFile(ctx context.Context, address, mimetype, path string, limit int64) (int64, error) {
	if !FileURL(address) {
		return 0, errors.New("arquivo hospedado fora do Slack")
	}
	info, err := os.Lstat(filepath.Join(s.Root, "bot_token"))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return 0, errors.New("credencial indisponível")
	}
	data, err := os.ReadFile(filepath.Join(s.Root, "bot_token"))
	if err != nil {
		return 0, errors.New("credencial indisponível")
	}
	defer clear(data)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return 0, errors.New("endereço inválido")
	}
	req.Header.Set("Authorization", "Bearer "+string(bytes.TrimSpace(data)))
	resp, err := transfer.Do(req)
	if err != nil {
		return 0, errors.New("falha de rede")
	}
	defer resp.Body.Close()
	// Without access Slack answers with a sign-in page or a redirect to it.
	if resp.StatusCode != http.StatusOK || strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") && !strings.Contains(mimetype, "html") {
		return 0, errors.New("o bot não tem acesso ao arquivo")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return 0, errors.New("falha ao gravar")
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, limit+1))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil && n > limit {
		err = errors.New("arquivo acima do limite")
	} else if err != nil {
		err = errors.New("download interrompido")
	}
	if err != nil {
		os.Remove(path)
		return 0, err
	}
	return n, nil
}

func PutFile(ctx context.Context, address string, data []byte) error {
	if !FileURL(address) {
		return errors.New("destino de upload inesperado")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(data))
	if err != nil {
		return errors.New("destino de upload inválido")
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := transfer.Do(req)
	if err != nil {
		return errors.New("falha de rede")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return errors.New("o Slack recusou o arquivo")
	}
	return nil
}
