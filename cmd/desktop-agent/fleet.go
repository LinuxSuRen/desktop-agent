package main

import (
	"context"
	"log"
	"time"

	pb "github.com/linuxsuren/desktop-agent/api/fleet"
	"google.golang.org/grpc/status"
)

const (
	heartbeatInterval = 10 * time.Second
	fleetSilence      = 35 * time.Second
	maxFleetJPEG      = 2 << 20
)

func (s *service) fleetInfo(ctx context.Context) *pb.Info {
	caps, _ := s.Capabilities(ctx, nil)
	info := &pb.Info{Capabilities: caps.Available}
	if s.locked != nil && s.check("locked") == nil {
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		if locked, err := s.locked(probe); err == nil {
			info.Locked = &locked
		}
		cancel()
	}
	if s.check("camera") == nil {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		ids, err := s.list(ctx)
		if err == nil {
			info.Cameras = ids
		} else if ctx.Err() == nil {
			log.Printf("fleet camera list: %v", err)
		}
	}
	return info
}

func (s *service) runFleet(ctx context.Context, client pb.FleetClient) error {
	backoff := time.Second
	seen := make(map[string]int64)
	for ctx.Err() == nil {
		started := time.Now()
		err := s.session(ctx, client, seen)
		if ctx.Err() != nil {
			break
		}
		if time.Since(started) >= fleetSilence {
			backoff = time.Second
		}
		log.Printf("fleet disconnected (%s); retrying in %s", status.Code(err), backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(30*time.Second, backoff*2)
	}
	return nil
}

func result(id string, ok bool) *pb.Report {
	return &pb.Report{Body: &pb.Report_Result{Result: &pb.Result{RequestId: id, Ok: ok}}}
}

// The event loop is the sole stream writer. Cancellation interrupts blocked
// gRPC writes as well as the active camera and any pending desktop operation.
func (s *service) session(parent context.Context, client pb.FleetClient, seen map[string]int64) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	info := s.fleetInfo(ctx)
	silence := time.AfterFunc(fleetSilence, cancel)
	defer silence.Stop()
	stream, err := client.Connect(ctx)
	if err != nil {
		return err
	}
	if err = stream.Send(&pb.Report{Body: &pb.Report_Hello{Hello: info}}); err != nil {
		return err
	}
	commands := make(chan *pb.Command)
	go func() {
		defer cancel()
		for {
			cmd, err := stream.Recv()
			if err != nil {
				return
			}
			select {
			case commands <- cmd:
			case <-ctx.Done():
				return
			}
		}
	}()
	// Start enumeration halfway through each interval so a slow camera
	// probe cannot delay a heartbeat or stall dispatch of control commands.
	refreshed := make(chan *pb.Info, 1)
	probe := time.NewTimer(heartbeatInterval / 2)
	defer probe.Stop()
	heartbeat := time.NewTicker(heartbeatInterval)
	defer heartbeat.Stop()
	refreshing := false
	var capture <-chan *pb.Report
	var stop context.CancelFunc
	var control <-chan *pb.Report
	for {
		var report *pb.Report
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-probe.C:
			if !refreshing {
				refreshing = true
				go func() { refreshed <- s.fleetInfo(ctx) }()
			}
			continue
		case current := <-refreshed:
			refreshing = false
			info = current
			continue
		case <-heartbeat.C:
			probe.Reset(heartbeatInterval / 2)
			report = &pb.Report{Body: &pb.Report_Heartbeat{Heartbeat: info}}
		case report = <-control:
			control = nil
		case report = <-capture:
			if report.GetResult() != nil {
				stop()
				capture = nil
			}
		case cmd := <-commands:
			silence.Reset(fleetSilence)
			if cmd.Action == "ping" {
				continue
			}
			report = result(cmd.RequestId, false)
			if cmd.RequestId != "" {
				switch cmd.Action {
				case "configure":
					if stop != nil {
						stop()
						capture = nil
					}
					if cmd.CameraId == "" {
						report = result(cmd.RequestId, true)
					} else if s.check("camera") == nil && cmd.Fps >= 1 && cmd.Fps <= 5 {
						capture, stop = s.startCapture(ctx, cmd)
						report = result(cmd.RequestId, true)
					}
				case "lock", "wake":
					if acceptControl(seen, cmd) && control == nil && s.check(cmd.Action) == nil {
						done := make(chan *pb.Report, 1)
						control = done
						go s.controlFleet(ctx, cmd, done)
						continue
					}
				}
			}
		}
		if err := stream.Send(report); err != nil {
			return err
		}
	}
}

// Keep the replay window across reconnects; fail closed if the limit is hit.
func acceptControl(seen map[string]int64, cmd *pb.Command) bool {
	now := time.Now().UnixMilli()
	for id, expiry := range seen {
		if expiry <= now {
			delete(seen, id)
		}
	}
	if cmd.ExpiresMs <= now || seen[cmd.RequestId] != 0 || len(seen) >= 1024 {
		return false
	}
	seen[cmd.RequestId] = cmd.ExpiresMs
	return true
}

func (s *service) controlFleet(ctx context.Context, cmd *pb.Command, done chan<- *pb.Report) {
	ctx, cancel := context.WithDeadline(ctx, time.UnixMilli(cmd.ExpiresMs))
	defer cancel()
	err := ctx.Err()
	if err == nil {
		switch cmd.Action {
		case "lock":
			_, err = s.Lock(ctx, nil)
		case "wake":
			_, err = s.Wake(ctx, nil)
		}
	}
	log.Printf("fleet action=%s status=%s", cmd.Action, status.Code(err))
	done <- result(cmd.RequestId, err == nil)
}

// Each configure owns a separate channel. Replacing the channel prevents even
// a pending send from an old camera from crossing configuration boundaries.
func (s *service) startCapture(parent context.Context, cmd *pb.Command) (<-chan *pb.Report, context.CancelFunc) {
	ctx, stop := context.WithCancel(parent)
	events := make(chan *pb.Report)
	go s.captureFleet(ctx, cmd, events)
	return events, stop
}

func (s *service) captureFleet(ctx context.Context, cmd *pb.Command, out chan<- *pb.Report) {
	defer func() {
		select {
		case out <- result(cmd.RequestId, false):
		case <-ctx.Done():
		}
	}()
	frames, err := s.subscribe(ctx, cmd.CameraId)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("fleet camera: %v", err)
		}
		return
	}
	sample := time.NewTicker(time.Second / time.Duration(cmd.Fps))
	defer sample.Stop()
	stalled := time.NewTimer(10 * time.Second)
	defer stalled.Stop()
	var latest *pb.Frame
	for {
		select {
		case <-ctx.Done():
			return
		case <-stalled.C:
			return
		case b, ok := <-frames:
			if !ok || len(b) == 0 || len(b) > maxFleetJPEG {
				return
			}
			stalled.Reset(10 * time.Second)
			latest = &pb.Frame{Jpeg: b, ConfigurationId: cmd.RequestId, CapturedMs: time.Now().UnixMilli()}
		case <-sample.C:
			if latest != nil {
				select {
				case out <- &pb.Report{Body: &pb.Report_Frame{Frame: latest}}:
					latest = nil
				default:
				}
			}
		}
	}
}
