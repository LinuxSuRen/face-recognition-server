// Package desktop connects the screen guard to operator-configured desktop agents.
package desktop

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LinuxSuRen/face-recognition-server/internal/desktop/pb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

const EnvAgents = "FACE_RECOGNITION_DESKTOP_AGENTS"
const timeout = 4 * time.Second
const maxJPEG = 8 << 20

var validAlias = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
var errSource = errors.New("[FACE-4201] 远程摄像头地址无效，请重新选择")
var errRemote = errors.New("[FACE-4202] 远程桌面操作失败，请检查连接和权限")

type endpoint struct {
	Address    string `json:"address"`
	CA         string `json:"ca"`
	Cert       string `json:"cert"`
	Key        string `json:"key"`
	ServerName string `json:"server_name"`
}

type Client struct {
	alias string
	conn  *grpc.ClientConn
	rpc   pb.DesktopClient
}

type Agents map[string]*Client

func Load(path string) (Agents, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var config map[string]endpoint
	if err = json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	clients := make(Agents)
	for alias, ep := range config {
		client, err := connect(alias, ep)
		if err != nil {
			clients.Close()
			return nil, fmt.Errorf("agent %q: %w", alias, err)
		}
		clients[alias] = client
	}
	return clients, nil
}

func connect(alias string, ep endpoint) (*Client, error) {
	host, port, err := net.SplitHostPort(ep.Address)
	if !validAlias.MatchString(alias) || err != nil || host == "" || port == "" {
		return nil, errors.New("invalid alias or host:port")
	}
	roots := x509.NewCertPool()
	pem, err := os.ReadFile(ep.CA)
	if err != nil {
		return nil, err
	}
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("invalid CA")
	}
	pair, err := tls.LoadX509KeyPair(ep.Cert, ep.Key)
	if err != nil {
		return nil, err
	}
	creds := credentials.NewTLS(&tls.Config{RootCAs: roots, Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12, ServerName: ep.ServerName})
	conn, err := grpc.NewClient("passthrough:///"+ep.Address, grpc.WithTransportCredentials(creds), grpc.WithNoProxy())
	if err != nil {
		return nil, err
	}
	return &Client{alias, conn, pb.NewDesktopClient(conn)}, nil
}

func (a Agents) Close() {
	for _, c := range a {
		c.conn.Close()
	}
}

// Parse treats the ID as one opaque, escaped segment; never resolve a URL host from user input.
func Parse(spec string) (string, string, error) {
	alias, segment, ok := strings.Cut(strings.TrimPrefix(spec, "agent://"), "/")
	if !strings.HasPrefix(spec, "agent://") || !ok || !validAlias.MatchString(alias) || strings.ContainsAny(segment, "/?# ") {
		return "", "", errSource
	}
	id, err := url.PathUnescape(segment)
	if err != nil || id == "" || !utf8.ValidString(id) || strings.ContainsAny(id, "\x00\r\n\t") {
		return "", "", errSource
	}
	return alias, id, nil
}

func (a Agents) Resolve(spec string) (*Client, string, error) {
	alias, id, err := Parse(spec)
	if err != nil {
		return nil, "", err
	}
	if a[alias] == nil {
		return nil, "", errors.New("[FACE-4203] 未配置该远程桌面，请联系管理员")
	}
	return a[alias], id, nil
}

func (a Agents) Sources(ctx context.Context) []string {
	sources, _ := a.Discover(ctx)
	return sources
}

func (c *Client) failure(op string, err error) error {
	if err == nil {
		return nil
	}
	slog.Warn("[desktop] FACE-4202", "alias", c.alias, "operation", op, "error", err)
	return errRemote
}

func (c *Client) Describe() string { return "agent://" + c.alias }
func (c *Client) Lock(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err := c.rpc.Lock(ctx, &pb.Empty{})
	return c.failure("lock", err)
}

func (c *Client) Locked(ctx context.Context) (bool, bool) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	state, err := c.rpc.Locked(ctx, &pb.Empty{})
	if err != nil {
		c.failure("locked", err)
		return false, false
	}
	return state.Locked, true
}

func (c *Client) Wake(ctx context.Context, _ bool) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err := c.rpc.Wake(ctx, &pb.Empty{})
	return c.failure("wake", err)
}

// Unlock asks the desktop agent to execute its explicitly configured local
// unlock integration. The server never receives or handles desktop secrets.
func (c *Client) Unlock(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err := c.rpc.Unlock(ctx, &pb.Empty{})
	return c.failure("unlock", err)
}

// Stream closes the channel on failure so the guard's reconnect loop can retry.
func (c *Client) Stream(ctx context.Context, id string) (<-chan []byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	stream, err := c.rpc.Stream(ctx, &pb.Camera{Id: id}, grpc.MaxCallRecvMsgSize(maxJPEG+1024))
	if err != nil {
		cancel()
		return nil, c.failure("stream", err)
	}
	frames := make(chan []byte)
	go func() {
		defer close(frames)
		defer cancel()
		// A stalled camera must not leave a previously trusted frame live forever.
		watchdog := time.AfterFunc(15*time.Second, cancel)
		defer watchdog.Stop()
		for {
			img, err := stream.Recv()
			if err != nil {
				if ctx.Err() == nil {
					c.failure("stream", err)
				}
				return
			}
			if len(img.Jpeg) == 0 || len(img.Jpeg) > maxJPEG {
				c.failure("stream", errors.New("invalid frame size"))
				return
			}
			watchdog.Reset(15 * time.Second)
			select {
			case frames <- img.Jpeg:
			case <-ctx.Done():
				return
			}
		}
	}()
	return frames, nil
}
