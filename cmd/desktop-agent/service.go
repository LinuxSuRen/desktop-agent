package main

import (
	"context"
	"errors"
	"log"
	"os/exec"
	"slices"
	"sync"
	"time"

	pb "github.com/linuxsuren/desktop-agent/api/v1"
	"github.com/linuxsuren/desktop-agent/internal/camera"
	"github.com/linuxsuren/desktop-agent/internal/platform"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var features = []string{"lock", "wake", "unlock", "locked", "screenshot", "camera"}

func known(name string) bool { return slices.Contains(features, name) }

type service struct {
	pb.UnimplementedDesktopServer
	captureMu  sync.Mutex
	allowed    map[string]bool
	supported  func(string) bool
	lock, wake func(context.Context) error
	unlock     func(context.Context) error
	locked     func(context.Context) (bool, error)
	screenshot func(context.Context) ([]byte, error)
	list       func(context.Context) ([]string, error)
	subscribe  func(context.Context, string) (<-chan []byte, error)
}

func nativeService() *service {
	return &service{supported: func(name string) bool {
		if name == "camera" {
			_, err := exec.LookPath("ffmpeg")
			return err == nil
		}
		return platform.Supported(name)
	},
		lock: platform.Lock, wake: platform.Wake, unlock: platform.Unlock, locked: platform.Locked,
		screenshot: platform.Screenshot, list: camera.List, subscribe: camera.Subscribe,
	}
}

func (s *service) check(name string) error {
	if !s.allowed[name] {
		return status.Error(codes.PermissionDenied, "feature disabled")
	}
	if !s.supported(name) {
		return status.Error(codes.Unimplemented, "feature unsupported")
	}
	return nil
}

func (s *service) Capabilities(context.Context, *pb.Empty) (*pb.Features, error) {
	res := &pb.Features{}
	for _, f := range features {
		if s.check(f) == nil {
			res.Available = append(res.Available, f)
		}
	}
	return res, nil
}

func deviceError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, camera.ErrNotFound) {
		return status.Error(codes.NotFound, "camera not found")
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return status.FromContextError(err).Err()
	}
	log.Printf("device failure: %q", err.Error())
	return status.Error(codes.Unavailable, "device operation failed")
}

func (s *service) Lock(ctx context.Context, _ *pb.Empty) (*pb.Empty, error) {
	if err := s.check("lock"); err != nil {
		return nil, err
	}
	return &pb.Empty{}, deviceError(s.lock(ctx))
}

func (s *service) Wake(ctx context.Context, _ *pb.Empty) (*pb.Empty, error) {
	if err := s.check("wake"); err != nil {
		return nil, err
	}
	return &pb.Empty{}, deviceError(s.wake(ctx))
}

func (s *service) Unlock(ctx context.Context, _ *pb.Empty) (*pb.Empty, error) {
	if err := s.check("unlock"); err != nil {
		return nil, err
	}
	return &pb.Empty{}, deviceError(s.unlock(ctx))
}

func (s *service) Locked(ctx context.Context, _ *pb.Empty) (*pb.State, error) {
	if err := s.check("locked"); err != nil {
		return nil, err
	}
	v, err := s.locked(ctx)
	return &pb.State{Locked: v}, deviceError(err)
}

func imageMessage(data []byte) (*pb.Image, error) {
	if len(data) == 0 || len(data) > 8<<20 {
		return nil, status.Error(codes.ResourceExhausted, "invalid image size")
	}
	return &pb.Image{Jpeg: data, UnixMillis: time.Now().UnixMilli()}, nil
}

func (s *service) Screenshot(ctx context.Context, _ *pb.Empty) (*pb.Image, error) {
	if err := s.check("screenshot"); err != nil {
		return nil, err
	}
	// Avoid decoding several full-resolution desktops at once.
	if !s.captureMu.TryLock() {
		return nil, status.Error(codes.ResourceExhausted, "capture busy")
	}
	defer s.captureMu.Unlock()
	data, err := s.screenshot(ctx)
	if err != nil {
		return nil, deviceError(err)
	}
	return imageMessage(data)
}

func (s *service) Cameras(ctx context.Context, _ *pb.Empty) (*pb.Devices, error) {
	if err := s.check("camera"); err != nil {
		return nil, err
	}
	ids, err := s.list(ctx)
	if err != nil {
		return nil, deviceError(err)
	}
	res := &pb.Devices{}
	for _, id := range ids {
		res.Cameras = append(res.Cameras, &pb.Camera{Id: id})
	}
	return res, nil
}

func (s *service) Stream(req *pb.Camera, stream grpc.ServerStreamingServer[pb.Image]) error {
	if err := s.check("camera"); err != nil {
		return err
	}
	if req.Id == "" {
		return status.Error(codes.InvalidArgument, "camera id required")
	}
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	frames, err := s.subscribe(ctx, req.Id)
	if err != nil {
		return deviceError(err)
	}
	for {
		select {
		case <-ctx.Done():
			return deviceError(ctx.Err())
		case b, ok := <-frames:
			if !ok {
				return status.Error(codes.Unavailable, "camera stopped")
			}
			msg, err := imageMessage(b)
			if err != nil {
				return err
			}
			if err := stream.Send(msg); err != nil {
				return err
			}
		}
	}
}
