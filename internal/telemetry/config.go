package telemetry

import (
	"errors"
	"io"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const defaultListen = "127.0.0.1:0"

// Config enables a loopback JSON receiver and an OTLP/HTTP destination.
type Config struct {
	Endpoint          string            `yaml:"endpoint"`
	Listen            string            `yaml:"listen,omitempty"`
	Protocol          string            `yaml:"protocol,omitempty"`
	AuthorizationFile string            `yaml:"authorizationFile,omitempty"`
	Resource          map[string]string `yaml:"resource,omitempty"`
}

// Validate checks the configuration without opening files or network connections.
func (c Config) Validate() error {
	if c.Listen != "" {
		addr, err := netip.ParseAddrPort(c.Listen)
		if err != nil || !addr.Addr().IsLoopback() || addr.Addr().Zone() != "" {
			return errors.New("listen requires a loopback IP and port")
		}
	}
	if c.Protocol != "" && c.Protocol != "http/protobuf" && c.Protocol != "http/json" {
		return errors.New("protocol must be http/protobuf or http/json")
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(c.Endpoint, "?#") || strings.HasSuffix(u.Host, ":") {
		return errors.New("endpoint must be an HTTP(S) base URL without credentials, query or fragment")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return errors.New("invalid endpoint port")
		}
	}
	path := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(path, "/v1/metrics") || strings.HasSuffix(path, "/v1/logs") || strings.HasSuffix(path, "/v1/traces") {
		return errors.New("omit the signal path from endpoint")
	}
	if c.AuthorizationFile != "" {
		ip, _ := netip.ParseAddr(u.Hostname())
		if u.Scheme != "https" && !ip.IsLoopback() {
			return errors.New("authorizationFile requires HTTPS or a loopback IP destination")
		}
		if strings.ContainsRune(c.AuthorizationFile, 0) {
			return errors.New("invalid authorizationFile path")
		}
	}
	if _, ok := c.Resource["pluto.plugin"]; ok {
		return errors.New("pluto.plugin is reserved")
	}
	if name, ok := c.Resource["service.name"]; ok && strings.TrimSpace(name) == "" {
		return errors.New("empty service.name")
	}
	_, err = attributes(c.resource("plugin"))
	return err
}

func (c Config) resource(name string) map[string]string {
	r := map[string]string{"service.name": "pluto", "pluto.plugin": name}
	maps.Copy(r, c.Resource)
	return r
}

func readAuthorization(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	const limit = 8192
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return "", errors.New("authorizationFile must be a readable regular file of at most 8192 bytes")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", errors.New("cannot open authorizationFile")
	}
	defer file.Close()
	b, err := io.ReadAll(io.LimitReader(file, limit+1))
	header := strings.TrimSpace(string(b))
	if err != nil || len(b) > limit || header == "" || strings.IndexFunc(header, func(r rune) bool { return r < 32 || r > 126 }) >= 0 {
		return "", errors.New("authorizationFile must contain a single printable ASCII header value")
	}
	return header, nil
}
