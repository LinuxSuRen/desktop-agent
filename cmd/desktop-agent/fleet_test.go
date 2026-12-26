package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	pb "github.com/linuxsuren/desktop-agent/api/fleet"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

type enrollmentServer struct {
	pb.UnimplementedFleetServer
	ca    *x509.Certificate
	key   ed25519.PrivateKey
	token string
}

func (s *enrollmentServer) Register(_ context.Context, r *pb.Registration) (*pb.Identity, error) {
	block, _ := pem.Decode(r.CsrPem)
	if block == nil || block.Type != "CERTIFICATE REQUEST" || r.Name != "test" || r.Platform != runtime.GOOS || r.Token != s.token {
		return nil, errors.New("bad registration")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || csr.CheckSignature() != nil {
		return nil, errors.New("bad CSR")
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(3), NotBefore: s.ca.NotBefore, NotAfter: s.ca.NotAfter, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, s.ca, csr.PublicKey, s.key)
	if err != nil {
		return nil, err
	}
	return &pb.Identity{DeviceId: 42, CertPem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}, nil
}

func TestEnrollment(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	check(t, err)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	root, err := x509.CreateCertificate(rand.Reader, ca, ca, pub, key)
	check(t, err)
	serverPub, serverKey, err := ed25519.GenerateKey(rand.Reader)
	check(t, err)
	server := &x509.Certificate{SerialNumber: big.NewInt(2), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, server, ca, serverPub, key)
	check(t, err)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: serverKey}}})))
	encode := base64.RawURLEncoding.EncodeToString
	token := "v1." + encode(root) + "." + encode(make([]byte, 32))
	pb.RegisterFleetServer(srv, &enrollmentServer{ca: ca, key: key, token: token})
	go srv.Serve(ln)
	defer srv.Stop()
	path := filepath.Join(t.TempDir(), "private", "identity.json")
	register := func(tok string) error {
		return enroll(t.Context(), path, "https://"+ln.Addr().String(), "test", "lock", strings.NewReader(tok+"\n"))
	}
	wrong, err := x509.CreateCertificate(rand.Reader, ca, ca, serverPub, serverKey)
	check(t, err)
	for _, bad := range []string{"", "v1.invalid.invalid", strings.Replace(token, encode(root), encode(wrong), 1)} {
		if register(bad) == nil {
			t.Fatal("accepted invalid enrollment")
		}
	}
	check(t, register(token))
	if register(token) == nil {
		t.Fatal("overwrote identity")
	}
	c, err := loadIdentity(path)
	check(t, err)
	data, err := os.ReadFile(path)
	check(t, err)
	if bytes.Contains(data, []byte(token)) || c.DeviceID != 42 || c.Allow != "lock" {
		t.Fatal("invalid persisted identity")
	}
	cfg, err := c.transport()
	check(t, err)
	if cfg.ServerName != "127.0.0.1" || cfg.InsecureSkipVerify || cfg.MinVersion != tls.VersionTLS13 || len(cfg.Certificates) != 1 {
		t.Fatal("bad client TLS")
	}
	if runtime.GOOS == "linux" {
		dir := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", dir)
		entry := filepath.Join(dir, "autostart", "desktop-agent-fleet.desktop")
		check(t, run(t.Context(), []string{"autostart", "enable", "--config", path}))
		login, err := os.ReadFile(entry)
		check(t, err)
		if !bytes.Contains(login, []byte(` start --config "`+path+`"`)) || bytes.Contains(login, []byte("PRIVATE KEY")) {
			t.Fatal("unexpected login entry")
		}
		check(t, run(t.Context(), []string{"autostart", "disable"}))
		if _, err := os.Stat(entry); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("login entry remains")
		}
		check(t, os.Chmod(path, 0644))
		if _, err := loadIdentity(path); err == nil {
			t.Fatal("accepted publicly readable key")
		}
	}
	for _, bad := range []string{"http://localhost:9000", "https://user@host:90", "https://host:90/path", "https://host:90?key", "https://host", "https://host:65536"} {
		if _, err = fleetURL(bad); err == nil {
			t.Fatal(bad)
		}
	}
}

// Fake only the bidirectional transport, keeping the real event loop, timers,
// reconnect logic and cancellation inside the virtual clock.
type fakeFleet struct {
	pb.FleetClient
	commands chan *pb.Command
	reports  chan *pb.Report
}
type fakeStream struct {
	grpc.ClientStream
	ctx  context.Context
	peer *fakeFleet
}

func (f *fakeFleet) Connect(ctx context.Context, _ ...grpc.CallOption) (grpc.BidiStreamingClient[pb.Report, pb.Command], error) {
	return &fakeStream{ctx: ctx, peer: f}, nil
}
func (s *fakeStream) Send(r *pb.Report) error {
	select {
	case <-s.ctx.Done():
		return s.ctx.Err()
	case s.peer.reports <- r:
		return nil
	}
}
func (s *fakeStream) Recv() (*pb.Command, error) {
	select {
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	case c := <-s.peer.commands:
		return c, nil
	}
}

func TestFleetSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := &fakeFleet{commands: make(chan *pb.Command), reports: make(chan *pb.Report, 16)}
		frames := make(chan []byte, 2)
		released := make(chan struct{}, 2)
		locks := make(chan struct{}, 2)
		s := &service{
			supported: func(string) bool { return true },
			list:      func(context.Context) ([]string, error) { return []string{"front"}, nil },
			lock:      func(context.Context) error { locks <- struct{}{}; return nil },
			subscribe: func(ctx context.Context, id string) (<-chan []byte, error) {
				if id != "front" {
					return nil, errors.New("unknown")
				}
				go func() { <-ctx.Done(); released <- struct{}{} }()
				return frames, nil
			},
		}
		if s.fleetPermissions("screenshot") == nil {
			t.Fatal("fleet permits screenshot")
		}
		check(t, s.fleetPermissions("camera,lock"))
		go s.runFleet(ctx, f)
		hello := (<-f.reports).GetHello()
		if !slices.Equal(hello.Cameras, []string{"front"}) || !slices.Equal(hello.Capabilities, []string{"lock", "camera"}) {
			t.Fatal(hello)
		}
		send := func(id, action, camera string, expiry int64) {
			f.commands <- &pb.Command{RequestId: id, Action: action, CameraId: camera, Fps: 5, ExpiresMs: expiry}
		}
		expect := func(id string, ok bool) {
			t.Helper()
			r := <-f.reports
			if got := r.GetResult(); got == nil || got.RequestId != id || got.Ok != ok {
				t.Fatal(r)
			}
		}
		future := time.Now().Add(time.Minute).UnixMilli()
		send("", "ping", "", 0)
		send("expired", "lock", "", 0)
		expect("expired", false)
		send("1", "lock", "", future)
		expect("1", true)
		send("1", "lock", "", future)
		expect("1", false)
		send("2", "wake", "", future)
		expect("2", false)
		send("3", "unlock", "", future)
		expect("3", false)
		if len(locks) != 1 {
			t.Fatal("lock count")
		}
		send("4", "configure", "front", 0)
		expect("4", true)
		now := time.Now().UnixMilli()
		frames <- []byte{1}
		frames <- []byte{2}
		frame := (<-f.reports).GetFrame()
		if frame == nil || frame.ConfigurationId != "4" || frame.CapturedMs != now || !bytes.Equal(frame.Jpeg, []byte{2}) {
			t.Fatal(frame)
		}
		send("5", "configure", "", 0)
		expect("5", true)
		<-released
		send("6", "configure", "invalid", 0)
		expect("6", true)
		expect("6", false)
		send("7", "configure", "front", 0)
		expect("7", true)
		frames <- make([]byte, maxFleetJPEG+1)
		expect("7", false)
		<-released
		send("8", "configure", "front", 0)
		expect("8", true)
		close(frames)
		expect("8", false)
		<-released
		for range 3 {
			if (<-f.reports).GetHeartbeat() == nil {
				t.Fatal("missing heartbeat")
			}
		}
		if (<-f.reports).GetHello() == nil {
			t.Fatal("missing reconnect after silence")
		}
		send("1", "lock", "", future)
		expect("1", false)
		frames = make(chan []byte)
		send("9", "configure", "front", 0)
		expect("9", true)
		cancel()
		<-released
	})
}

func TestLoginEntry(t *testing.T) {
	if _, err := loginEntry("linux", "/bin/agent", "evil\nExec=foo"); err == nil {
		t.Fatal("newline accepted")
	}
	data, err := loginEntry("linux", "/opt/a b", "/tmp/100% $x")
	check(t, err)
	if !strings.Contains(data, `Exec="/opt/a b" start --config "/tmp/100%% \\$x"`) {
		t.Fatal(data)
	}
	data, err = loginEntry("darwin", "/opt/a&b", "<p>")
	check(t, err)
	if !strings.Contains(data, `<string>/opt/a&amp;b</string><string>start</string><string>--config</string><string>&lt;p&gt;</string>`) {
		t.Fatal(data)
	}
}
