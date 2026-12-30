package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	pb "github.com/linuxsuren/desktop-agent/api/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

var version = "v0.0.0-dev"

const maxMessage = 9 << 20

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 1 && (args[0] == "version" || args[0] == "--version") {
		fmt.Println(version)
		return nil
	}
	if len(args) > 0 {
		switch args[0] {
		case "register", "start", "autostart":
			return fleetCommand(ctx, args)
		}
	}
	if len(args) == 0 || (args[0] != "serve" && args[0] != "mcp") {
		return errors.New("usage: desktop-agent register|start|autostart|serve|mcp|version (use <command> -h for options)")
	}
	serve := args[0] == "serve"
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	addr := flags.String("addr", "127.0.0.1:9443", "listen or connect host:port")
	ca := flags.String("ca", "", "dedicated trusted peer CA PEM")
	cert := flags.String("cert", "", "certificate PEM")
	key := flags.String("key", "", "private key PEM")
	var allow, serverName string
	if serve {
		flags.StringVar(&allow, "allow", "", "comma-separated features: lock,wake,unlock,locked,screenshot,camera")
	} else {
		flags.StringVar(&serverName, "server-name", "", "server certificate DNS name override")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	cfg, err := transport(*ca, *cert, *key, serve)
	if err != nil {
		return err
	}
	if serve {
		s := nativeService()
		if err := s.configure(allow); err != nil {
			return err
		}
		ln, err := net.Listen("tcp", *addr)
		if err != nil {
			return err
		}
		defer ln.Close()
		srv := newServer(cfg, s)
		defer srv.Stop()
		go func() { <-ctx.Done(); srv.Stop() }()
		log.Printf("listening on %s (mTLS), allowed=%q", ln.Addr(), allow)
		return srv.Serve(ln)
	}
	cfg.ServerName = serverName
	conn, err := grpc.NewClient("passthrough:///"+*addr, grpc.WithNoProxy(),
		grpc.WithTransportCredentials(credentials.NewTLS(cfg)), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxMessage)))
	if err != nil {
		return err
	}
	defer conn.Close()
	return tools(pb.NewDesktopClient(conn)).Run(ctx, &mcp.StdioTransport{})
}

func transport(ca, cert, key string, server bool) (*tls.Config, error) {
	if ca == "" || cert == "" || key == "" {
		return nil, errors.New("-ca, -cert and -key are required")
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return nil, err
	}
	pem, err := os.ReadFile(ca)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("invalid CA PEM")
	}
	cfg := &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13}
	if server {
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
		cfg.ClientCAs = pool
	} else {
		cfg.RootCAs = pool
	}
	return cfg, nil
}

func audit(ctx context.Context, method string, err error) {
	p, _ := peer.FromContext(ctx)
	var id string
	if p != nil {
		if info, ok := p.AuthInfo.(credentials.TLSInfo); ok && len(info.State.PeerCertificates) > 0 {
			id = info.State.PeerCertificates[0].SerialNumber.String()
		}
	}
	log.Printf("client_serial=%q rpc=%s status=%s", id, method, status.Code(err))
}

func newServer(cfg *tls.Config, s pb.DesktopServer) *grpc.Server {
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(cfg)), grpc.MaxRecvMsgSize(4096), grpc.MaxSendMsgSize(maxMessage), grpc.MaxConcurrentStreams(16),
		grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			res, err := h(ctx, req)
			audit(ctx, info.FullMethod, err)
			return res, err
		}),
		grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, h grpc.StreamHandler) error {
			audit(ss.Context(), info.FullMethod+":start", nil)
			err := h(srv, ss)
			audit(ss.Context(), info.FullMethod+":end", err)
			return err
		}))
	pb.RegisterDesktopServer(srv, s)
	return srv
}

func (s *service) configure(raw string) error {
	s.allowed = make(map[string]bool)
	if raw == "" {
		return nil
	}
	for _, name := range strings.Split(raw, ",") {
		if !known(name) {
			return fmt.Errorf("unknown capability %q", name)
		}
		s.allowed[name] = true
	}
	return nil
}
