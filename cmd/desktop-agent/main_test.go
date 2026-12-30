package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/linuxsuren/desktop-agent/api/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func testTLS(t *testing.T) (*tls.Config, *tls.Config) {
	dir := t.TempDir()
	write := func(name, kind string, der []byte) string {
		p := filepath.Join(dir, name)
		check(t, os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0600))
		return p
	}
	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	check(t, err)
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, caPub, caKey)
	check(t, err)
	root := write("ca", "CERTIFICATE", der)
	config := func(server bool) *tls.Config {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		check(t, err)
		leaf := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
		if server {
			leaf.SerialNumber = big.NewInt(3)
			leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		}
		der, err := x509.CreateCertificate(rand.Reader, leaf, ca, pub, caKey)
		check(t, err)
		pk, err := x509.MarshalPKCS8PrivateKey(key)
		check(t, err)
		cfg, err := transport(root, write("cert", "CERTIFICATE", der), write("key", "PRIVATE KEY", pk), server)
		check(t, err)
		return cfg
	}
	return config(true), config(false)
}

func TestDesktop(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var locked atomic.Bool
	var unlocked atomic.Bool
	frame := []byte{0xff, 0xd8, 0xff, 0xd9}
	released := make(chan struct{}, 1)
	s := &service{supported: func(f string) bool { return f != "wake" }, lock: func(context.Context) error { locked.Store(true); return nil }, unlock: func(context.Context) error { unlocked.Store(true); return nil }, locked: func(context.Context) (bool, error) { return locked.Load(), nil }, list: func(context.Context) ([]string, error) { return []string{"front"}, nil }, subscribe: func(ctx context.Context, id string) (<-chan []byte, error) {
		ch := make(chan []byte, 1)
		ch <- frame
		go func() { <-ctx.Done(); released <- struct{}{} }()
		return ch, nil
	}}
	check(t, s.configure("camera,locked,lock,wake,unlock"))
	server, client := testTLS(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	srv := newServer(server, s)
	go srv.Serve(ln)
	defer srv.Stop()
	dial := func(cfg *tls.Config) pb.DesktopClient {
		conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
		check(t, err)
		t.Cleanup(func() { conn.Close() })
		return pb.NewDesktopClient(conn)
	}
	anon := client.Clone()
	anon.Certificates = nil
	if _, err := dial(anon).Lock(ctx, &pb.Empty{}); err == nil || locked.Load() {
		t.Fatal("unauthenticated lock")
	}
	rpc := dial(client)
	if _, err := rpc.Screenshot(ctx, &pb.Empty{}); status.Code(err) != codes.PermissionDenied {
		t.Fatal(err)
	}
	if _, err := rpc.Wake(ctx, &pb.Empty{}); status.Code(err) != codes.Unimplemented {
		t.Fatal(err)
	}
	if _, err := rpc.Unlock(ctx, &pb.Empty{}); err != nil || !unlocked.Load() {
		t.Fatalf("unlock request failed: %v", err)
	}
	a, b := mcp.NewInMemoryTransports()
	ss, err := tools(rpc).Connect(ctx, a, nil)
	check(t, err)
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1.0.0"}, nil).Connect(ctx, b, nil)
	check(t, err)
	defer cs.Close()
	call := func(name string, args map[string]any) *mcp.CallToolResult {
		r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		check(t, err)
		return r
	}
	if !call("screenshot", map[string]any{}).IsError {
		t.Fatal("MCP bypassed authorization")
	}
	for _, name := range []string{"capabilities", "cameras", "lock", "locked"} {
		if r := call(name, map[string]any{}); r.IsError || len(r.Content) == 0 {
			t.Fatalf("%s: %#v", name, r)
		}
	}
	if !locked.Load() {
		t.Fatal("lock not called")
	}
	r := call("camera_frame", map[string]any{"id": "front"})
	if r.IsError || len(r.Content) != 1 {
		t.Fatal(r)
	}
	if img, ok := r.Content[0].(*mcp.ImageContent); !ok || !bytes.Equal(img.Data, frame) {
		t.Fatal("frame mismatch")
	}
	select {
	case <-released:
	case <-ctx.Done():
		t.Fatal("stream leaked")
	}
}

func TestDefaultDeny(t *testing.T) {
	s := nativeService()
	check(t, s.configure(""))
	for _, f := range features {
		if status.Code(s.check(f)) != codes.PermissionDenied {
			t.Fatal(f)
		}
	}
	if s.configure("shell") == nil {
		t.Fatal("unexpected feature")
	}
}
