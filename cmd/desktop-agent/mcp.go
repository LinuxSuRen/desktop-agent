package main

import (
	"context"
	"errors"
	"time"

	pb "github.com/linuxsuren/desktop-agent/api/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

type empty struct{}
type cameraInput struct {
	ID string `json:"id" jsonschema:"Exact camera ID from cameras"`
}

func toolError(err error) error { return errors.New(status.Code(err).String()) }

func addUnary[T any](srv *mcp.Server, name, description string, call func(context.Context, *pb.Empty, ...grpc.CallOption) (*T, error)) {
	mcp.AddTool(srv, &mcp.Tool{Name: name, Description: description}, func(ctx context.Context, _ *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, any, error) {
		ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		res, err := call(ctx, &pb.Empty{})
		if err != nil {
			return nil, nil, toolError(err)
		}
		switch r := any(res).(type) {
		case *pb.Empty:
			return nil, map[string]bool{"accepted": true}, nil
		case *pb.State:
			return nil, map[string]bool{"locked": r.Locked}, nil
		case *pb.Image:
			return picture(r), nil, nil
		case *pb.Features:
			return nil, map[string]any{"available": append([]string{}, r.Available...)}, nil
		case *pb.Devices:
			ids := []string{}
			for _, c := range r.Cameras {
				ids = append(ids, c.Id)
			}
			return nil, map[string]any{"cameras": ids}, nil
		}
		return nil, nil, errors.New("unexpected response")
	})
}

func picture(img *pb.Image) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{MIMEType: "image/jpeg", Data: img.Jpeg}}}
}

func tools(client pb.DesktopClient) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "desktop-agent", Version: version}, nil)
	addUnary(srv, "capabilities", "List enabled desktop capabilities", client.Capabilities)
	addUnary(srv, "lock", "Lock the desktop session", client.Lock)
	addUnary(srv, "locked", "Check if the session is locked", client.Locked)
	addUnary(srv, "wake", "Turn on the display without unlocking", client.Wake)
	addUnary(srv, "unlock", "Request the locally configured desktop unlock action", client.Unlock)
	addUnary(srv, "screenshot", "Capture the desktop as a JPEG", client.Screenshot)
	addUnary(srv, "cameras", "List available camera IDs", client.Cameras)
	mcp.AddTool(srv, &mcp.Tool{Name: "camera_frame", Description: "Take one JPEG from a camera"}, func(ctx context.Context, _ *mcp.CallToolRequest, in cameraInput) (*mcp.CallToolResult, any, error) {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		stream, err := client.Stream(ctx, &pb.Camera{Id: in.ID})
		if err != nil {
			return nil, nil, toolError(err)
		}
		img, err := stream.Recv()
		if err != nil {
			return nil, nil, toolError(err)
		}
		return picture(img), nil, nil
	})
	return srv
}
