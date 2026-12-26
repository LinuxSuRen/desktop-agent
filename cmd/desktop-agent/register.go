package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	pb "github.com/linuxsuren/desktop-agent/api/fleet"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

// The enrollment token never becomes part of the persisted identity.
type fleetConfig struct {
	Server   string `json:"server"`
	DeviceID int64  `json:"device_id"`
	Allow    string `json:"allow"`
	CA       []byte `json:"ca_der"`
	Cert     string `json:"cert_pem"`
	Key      string `json:"key_pem"`
}

func fleetCommand(ctx context.Context, args []string) error {
	op, args := args[0], args[1:]
	if op == "autostart" {
		if len(args) == 1 && args[0] == "disable" {
			return autostart("")
		}
		if len(args) == 0 || args[0] != "enable" {
			return errors.New("usage: desktop-agent autostart enable [--config PATH] | disable")
		}
		args = args[1:]
	}
	flags := flag.NewFlagSet(op, flag.ContinueOnError)
	path := flags.String("config", "", "private identity file (default: desktop-agent/fleet.json in user config directory)")
	var server, name, allow string
	if op == "register" {
		flags.StringVar(&server, "server", "", "https://HOST:PORT of the Face fleet listener")
		flags.StringVar(&name, "name", "", "device display name")
		flags.StringVar(&allow, "allow", "lock,locked", "local permissions: camera,lock,locked,wake; use empty string for none")
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if *path == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		*path = filepath.Join(dir, "desktop-agent", "fleet.json")
	}
	s := nativeService()
	if op == "register" {
		if strings.TrimSpace(name) == "" {
			return errors.New("--name is required")
		}
		if err := s.fleetPermissions(allow); err != nil {
			return err
		}
		return enroll(ctx, *path, server, name, allow, os.Stdin)
	}
	cfg, err := loadIdentity(*path)
	if err != nil {
		return err
	}
	if err = s.fleetPermissions(cfg.Allow); err != nil {
		return err
	}
	conn, err := cfg.client()
	if err != nil {
		return err
	}
	defer conn.Close()
	if op == "autostart" {
		abs, err := filepath.Abs(*path)
		if err != nil {
			return err
		}
		return autostart(abs)
	}
	log.Printf("fleet device=%d allowed=%q", cfg.DeviceID, cfg.Allow)
	return s.runFleet(ctx, pb.NewFleetClient(conn))
}

func (s *service) fleetPermissions(allow string) error {
	if err := s.configure(allow); err != nil {
		return err
	}
	if s.allowed["screenshot"] {
		return errors.New("screenshot is unavailable in fleet mode")
	}
	return nil
}

func loadIdentity(path string) (fleetConfig, error) {
	var c fleetConfig
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return c, err
	}
	if !st.Mode().IsRegular() || (runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0) {
		return c, errors.New("use a private identity file accessible only by its owner (0600)")
	}
	data, err := io.ReadAll(io.LimitReader(f, 65536))
	if err != nil {
		return c, err
	}
	if json.Unmarshal(data, &c) != nil || c.DeviceID <= 0 || c.Cert == "" || c.Key == "" {
		return c, errors.New("invalid fleet identity")
	}
	return c, nil
}

func fleetURL(server string) (*url.URL, error) {
	u, err := url.Parse(server)
	if err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && (u.EscapedPath() == "" || u.EscapedPath() == "/") && !strings.ContainsAny(server, "?#%") {
		if port, err := strconv.ParseUint(u.Port(), 10, 16); err == nil && port != 0 {
			return u, nil
		}
	}
	return nil, errors.New("--server must be https://HOST:PORT")
}

func (c fleetConfig) transport() (*tls.Config, error) {
	u, err := fleetURL(c.Server)
	if err != nil {
		return nil, err
	}
	ca, err := x509.ParseCertificate(c.CA)
	if err != nil || !ca.IsCA {
		return nil, errors.New("invalid fleet CA")
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, ServerName: u.Hostname(), RootCAs: pool}
	if c.Cert != "" || c.Key != "" {
		pair, err := tls.X509KeyPair([]byte(c.Cert), []byte(c.Key))
		if err != nil {
			return nil, err
		}
		leaf, err := x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return nil, err
		}
		if _, err = leaf.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
			return nil, err
		}
		cfg.Certificates = []tls.Certificate{pair}
	}
	return cfg, nil
}

func (c fleetConfig) client() (*grpc.ClientConn, error) {
	cfg, err := c.transport()
	if err != nil {
		return nil, err
	}
	u, _ := fleetURL(c.Server)
	return grpc.NewClient("passthrough:///"+u.Host, grpc.WithNoProxy(), grpc.WithTransportCredentials(credentials.NewTLS(cfg)), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(64<<10)))
}

func enroll(ctx context.Context, path, server, name, allow string, input io.Reader) error {
	if _, err := fleetURL(server); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	// Reserve the destination before consuming a one-time token. Never overwrite an identity.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	saved := false
	defer func() {
		if !saved {
			f.Close()
			os.Remove(path)
		}
	}()
	fmt.Fprint(os.Stderr, "One-time Face enrollment token: ")
	lines := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(input)
		if scanner.Scan() {
			lines <- strings.TrimSpace(scanner.Text())
		}
		close(lines)
	}()
	var token string
	select {
	case <-ctx.Done():
		return ctx.Err()
	case token = <-lines:
	}
	if token == "" {
		return errors.New("missing enrollment token")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != "v1" {
		return errors.New("invalid enrollment token")
	}
	secret, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(secret) != 32 {
		return errors.New("invalid enrollment token")
	}
	ca, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return errors.New("invalid enrollment token")
	}
	c := fleetConfig{Server: server, Allow: allow, CA: ca}
	conn, err := c.client()
	if err != nil {
		return err
	}
	defer conn.Close()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	id, err := pb.NewFleetClient(conn).Register(ctx, &pb.Registration{Token: token, Name: name, Platform: runtime.GOOS, CsrPem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr})})
	if err != nil {
		return fmt.Errorf("registration failed (%s); check address, certificate and token", status.Code(err))
	}
	if id.DeviceId <= 0 || len(id.CertPem) == 0 {
		return errors.New("missing device identity")
	}
	c.DeviceID = id.DeviceId
	c.Cert = string(id.CertPem)
	c.Key = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
	if _, err = c.transport(); err != nil {
		return err
	}
	if err = json.NewEncoder(f).Encode(c); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	saved = true
	fmt.Printf("Registered device %d; local permissions: %q\n", c.DeviceID, c.Allow)
	return nil
}
