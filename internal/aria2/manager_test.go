package aria2

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cenkalti/rpc2"
	"github.com/gorilla/websocket"
	"github.com/m4rii0/rdtui/internal/app"
	"github.com/m4rii0/rdtui/internal/download"
	"github.com/m4rii0/rdtui/pkg/models"
	"github.com/siku2/arigo"
)

func TestRPCAdapterCloseInterruptsBlockedWrite(t *testing.T) {
	frameStarted := make(chan struct{})
	release := make(chan struct{})
	releasePeer := sync.OnceFunc(func() { close(release) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, req, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() {
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}()
		if tcp, ok := conn.UnderlyingConn().(*net.TCPConn); ok {
			_ = tcp.SetReadBuffer(1024)
		}
		_, reader, err := conn.NextReader()
		if err != nil {
			return
		}
		if _, err := io.ReadFull(reader, make([]byte, 1)); err != nil {
			return
		}
		close(frameStarted)
		<-release
	}))
	t.Cleanup(func() { releasePeer(); server.Close() })
	rpc, err := dialRPC(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), "secret")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { releasePeer(); _ = rpc.Close() })
	callDone := make(chan error, 1)
	go func() {
		_, err := rpc.AddURI([]string{"https://example.com/" + strings.Repeat("x", 16<<20)}, nil)
		callDone <- err
	}()
	select {
	case <-frameStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("RPC frame did not reach peer")
	}
	closeDone := make(chan error, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				closeDone <- fmt.Errorf("close panicked during write: %v", p)
			}
		}()
		closeDone <- rpc.Close()
	}()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(time.Second):
		t.Error("close blocked behind active RPC write")
	}
	releasePeer()
	select {
	case err := <-callDone:
		if err == nil {
			t.Error("interrupted RPC succeeded")
		}
	case <-time.After(time.Second):
		t.Error("RPC write was not interrupted")
	}
}

// Gate below the real WebSocket/JSON-RPC/arigo stack, not at the rpcClient
// interface. Only closing the socket can release this active frame write.
type gatedWriteConn struct {
	net.Conn
	block     atomic.Bool
	entered   chan struct{}
	closed    chan struct{}
	failWrite chan struct{}
	enterOnce sync.Once
	closeOnce sync.Once
}

func (c *gatedWriteConn) Write(p []byte) (int, error) {
	if c.block.Load() {
		c.enterOnce.Do(func() { close(c.entered) })
		select {
		case <-c.closed:
		case <-c.failWrite:
		}
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

func (c *gatedWriteConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func blockedProductionRPC(t *testing.T) (*rpcAdapter, *gatedWriteConn) {
	t.Helper()
	releasePeer := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, req, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() {
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}()
		<-releasePeer
	}))
	t.Cleanup(func() { close(releasePeer); server.Close() })
	var gate *gatedWriteConn
	dialer := websocket.Dialer{NetDialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		gate = &gatedWriteConn{Conn: conn, entered: make(chan struct{}), closed: make(chan struct{}), failWrite: make(chan struct{})}
		return gate, nil
	}}
	conn, _, err := dialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	rpc := newRPCAdapter(conn, "secret")
	t.Cleanup(func() { _ = gate.Close(); _ = rpc.Close() })
	gate.block.Store(true) // The HTTP handshake has finished; gate RPC frames.
	return rpc, gate
}

func TestRPCAdapterGatedWriteInterruption(t *testing.T) {
	for _, mode := range []string{"concurrent-close", "manager-shutdown"} {
		t.Run(mode, func(t *testing.T) {
			rpc, gate := blockedProductionRPC(t)
			m := NewManager("")
			proc := newFakeProcess()
			waitDone := make(chan error, 1)
			m.rpc, m.process, m.waitDone = rpc, proc, waitDone
			m.mu.Lock()
			m.wg.Go(func() { m.watchProcess(proc, waitDone) })
			m.mu.Unlock()
			callDone := make(chan error, 1)
			finished := make(chan struct{})
			t.Cleanup(func() {
				_ = gate.Close() // Always break the gate even after a failed assertion.
				_ = proc.Kill()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := m.Shutdown(ctx); err != nil {
					t.Error(err)
				}
				select {
				case <-finished:
				case <-ctx.Done():
					t.Error("RPC worker did not drain")
				}
			})
			go func() {
				defer close(finished)
				if mode == "manager-shutdown" {
					_, err := m.StartDownload(t.Context(), lifecycleRequest(t))
					callDone <- err
				} else {
					_, err := rpc.AddURI([]string{"https://example.com/file"}, nil)
					callDone <- err
				}
			}()
			select {
			case <-gate.entered: // An actual production frame write is now blocked.
			case <-time.After(5 * time.Second):
				t.Fatal("RPC did not enter the frame-write gate")
			}
			closed := make(chan error, 8)
			expired := expiredContext(t)
			for range 8 {
				go func() {
					if mode == "manager-shutdown" {
						closed <- m.Shutdown(expired)
					} else {
						closed <- rpc.Close()
					}
				}()
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			for range 8 {
				select {
				case err := <-closed:
					if err != nil && !errors.Is(err, context.DeadlineExceeded) {
						t.Error(err)
					}
				case <-ctx.Done():
					t.Fatal("transport close blocked behind frame write")
				}
			}
			select {
			case <-gate.closed:
			case <-ctx.Done():
				t.Fatal("interruption did not close the socket")
			}
			select {
			case err := <-callDone:
				if err == nil {
					t.Fatal("interrupted add succeeded")
				}
				if mode == "manager-shutdown" && !errors.Is(err, download.ErrUncertainStart) {
					t.Fatalf("unknown add outcome: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("RPC did not return after socket closure")
			}
		})
	}
}

func TestRPCAdapterPreservesJSONRPCWire(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, req, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() {
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}()
		methods := []string{"aria2.getVersion", "aria2.addUri", "aria2.tellStatus", "aria2.forceRemove", "aria2.addUri"}
		results := []string{`{"version":"1.37.0","enabledFeatures":[]}`, `"owned-gid"`, `{"gid":"owned-gid","status":"active","totalLength":"12","completedLength":"3"}`, `"owned-gid"`}
		for i, method := range methods {
			var call struct {
				ID     uint64 `json:"id"`
				Method string `json:"method"`
				Params []any  `json:"params"`
			}
			if err := conn.ReadJSON(&call); err != nil {
				t.Error(err)
				return
			}
			if call.Method != method || len(call.Params) == 0 || call.Params[0] != "token:secret" {
				t.Errorf("unexpected RPC call: %+v", call)
				return
			}
			if method == "aria2.addUri" {
				uris, ok := call.Params[1].([]any)
				if !ok || len(uris) != 1 || uris[0] != "https://example.com/file" {
					t.Errorf("URI params: %+v", call.Params)
					return
				}
			}
			if method == "aria2.tellStatus" || method == "aria2.forceRemove" {
				if call.Params[1] != "owned-gid" {
					t.Errorf("wrong owned GID: %+v", call.Params)
					return
				}
			}
			var response string
			if i == 4 {
				response = fmt.Sprintf(`{"id":%d,"error":{"code":1,"message":"rejected"}}`, call.ID)
			} else {
				response = fmt.Sprintf(`{"id":%d,"result":%s}`, call.ID, results[i])
			}
			// Multiple independently framed responses exercise reader EOF handling.
			if err := conn.WriteMessage(websocket.TextMessage, []byte(response)); err != nil {
				t.Error(err)
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	rpc, err := dialRPC(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), "secret")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rpc.Close() })
	version, err := rpc.GetVersion()
	if err != nil || version.Version != "1.37.0" {
		t.Fatalf("version: %+v, %v", version, err)
	}
	gid, err := rpc.AddURI([]string{"https://example.com/file"}, nil)
	if err != nil || gid.GID != "owned-gid" {
		t.Fatalf("add: %+v, %v", gid, err)
	}
	status, err := rpc.TellStatus(gid.GID)
	if err != nil || status.GID != "owned-gid" || status.Status != "active" || status.TotalLength != 12 || status.CompletedLength != 3 {
		t.Fatalf("status: %+v, %v", status, err)
	}
	if err := rpc.ForceRemove(gid.GID); err != nil {
		t.Fatal(err)
	}
	_, err = rpc.AddURI([]string{"https://example.com/file"}, nil)
	if _, rejected := errors.AsType[rpc2.ServerError](err); !rejected {
		t.Fatalf("wire rejection was not explicit: %v", err)
	}
}

func TestRPCAdapterWriteFailureStillClosesSocket(t *testing.T) {
	rpc, gate := blockedProductionRPC(t)
	result := make(chan error, 1)
	go func() { _, err := rpc.AddURI([]string{"https://example.com/file"}, nil); result <- err }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case <-gate.entered:
	case <-ctx.Done():
		t.Fatal("RPC did not write a frame")
	}
	close(gate.failWrite) // Fail the writer without closing the live socket/reader.
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("write failure was lost")
		}
	case <-ctx.Done():
		t.Fatal("failed write did not return")
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- rpc.Close() }()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Error(err)
		}
	case <-ctx.Done():
		t.Fatal("close did not interrupt the reader after write failure")
	}
	select {
	case <-gate.closed:
	default:
		t.Fatal("failed write prevented socket closure")
	}
}

func TestResolveBinaryPathMissing(t *testing.T) {
	t.Parallel()

	_, err := resolveBinaryPath("definitely-missing-aria2c-binary")
	if !errors.Is(err, ErrBinaryNotFound) {
		t.Fatalf("resolveBinaryPath() error = %v, want %v", err, ErrBinaryNotFound)
	}
}

func TestBuildCommandArgsIncludesManagedRPCFlags(t *testing.T) {
	t.Parallel()

	args := buildCommandArgs(8123, "secret-token")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--enable-rpc=true",
		"--rpc-listen-all=false",
		"--rpc-listen-port=8123",
		"--rpc-secret=secret-token",
		"--no-conf=true",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("buildCommandArgs() missing %q in %v", want, args)
		}
	}
}

func TestWaitForReadyRetriesUntilVersionSucceeds(t *testing.T) {
	t.Parallel()

	m := NewManager("")
	ready := &fakeRPCClient{}
	attempts := 0
	m.dial = func(context.Context, string, string) (rpcClient, error) {
		attempts++
		if attempts < 3 {
			return &fakeRPCClient{versionErr: errors.New("not ready")}, nil
		}
		return ready, nil
	}
	m.startupPollInterval = time.Millisecond

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	client, err := m.waitForReady(ctx, websocketURL(6800), "secret", make(chan error))
	if err != nil {
		t.Fatalf("waitForReady() error = %v", err)
	}
	if client != ready {
		t.Fatalf("waitForReady() client mismatch")
	}
	if attempts != 3 {
		t.Fatalf("dial attempts = %d, want 3", attempts)
	}
}

func TestWaitForReadyFailsWhenProcessExits(t *testing.T) {
	t.Parallel()

	m := NewManager("")
	m.dial = func(context.Context, string, string) (rpcClient, error) {
		return nil, errors.New("dial failed")
	}
	m.startupPollInterval = time.Millisecond
	waitDone := make(chan error, 1)
	waitDone <- errors.New("bind failed")
	close(waitDone)

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	_, err := m.waitForReady(ctx, websocketURL(6800), "secret", waitDone)
	if err == nil || !strings.Contains(err.Error(), "bind failed") {
		t.Fatalf("waitForReady() error = %v, want bind failure", err)
	}
}

// A shutdown RPC cannot be delivered once Close interrupts the transport. The
// manager must stop its owned process anyway, not wait out a startup grace period.
func TestShutdownReapsProcessWhenRPCShutdownIsUndeliverable(t *testing.T) {
	t.Parallel()

	m := NewManager("")
	proc := newFakeProcess()
	rpc := &undeliverableShutdownRPC{closed: make(chan struct{})}
	waitDone := make(chan error, 1)
	m.process = proc
	m.rpc = rpc
	m.waitDone = waitDone
	m.mu.Lock()
	m.wg.Go(func() { m.watchProcess(proc, waitDone) })
	m.mu.Unlock()

	t.Cleanup(func() {
		_ = proc.Kill()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := m.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := m.Shutdown(ctx); err != nil {
		t.Fatalf("undeliverable RPC delayed process stop: %v", err)
	}
	if !proc.killed.Load() {
		t.Fatal("shutdown did not stop the owned process")
	}
	select {
	case <-waitDone:
	default:
		t.Fatal("shutdown returned before process reaping")
	}
	if err := m.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

type undeliverableShutdownRPC struct {
	fakeRPCClient
	closed chan struct{}
	once   sync.Once
}

func (r *undeliverableShutdownRPC) Shutdown() error {
	<-r.closed
	return io.ErrClosedPipe
}

func (r *undeliverableShutdownRPC) Close() error {
	r.once.Do(func() { close(r.closed) })
	return nil
}

type fakeRPCClient struct {
	versionErr     error
	shutdownErr    error
	shutdownCalled atomic.Bool
	closed         atomic.Bool
	onShutdown     func()
}

func (f *fakeRPCClient) AddURI([]string, *arigo.Options) (arigo.GID, error) {
	return arigo.GID{GID: "gid"}, nil
}

func (f *fakeRPCClient) TellStatus(string, ...string) (arigo.Status, error) {
	return arigo.Status{}, nil
}

func (f *fakeRPCClient) ForceRemove(string) error { return nil }

func (f *fakeRPCClient) GetVersion() (arigo.VersionInfo, error) {
	if f.versionErr != nil {
		return arigo.VersionInfo{}, f.versionErr
	}
	return arigo.VersionInfo{Version: "1.37.0"}, nil
}

func (f *fakeRPCClient) Shutdown() error {
	f.shutdownCalled.Store(true)
	if f.onShutdown != nil {
		f.onShutdown()
	}
	return f.shutdownErr
}

func (f *fakeRPCClient) Close() error {
	f.closed.Store(true)
	return nil
}

type fakeProcess struct {
	waitCh chan error
	killed atomic.Bool
	once   sync.Once
}

func newFakeProcess() *fakeProcess {
	return &fakeProcess{waitCh: make(chan error, 1)}
}

func (f *fakeProcess) Start() error {
	return nil
}

func (f *fakeProcess) Wait() error {
	return <-f.waitCh
}

func (f *fakeProcess) Kill() error {
	f.killed.Store(true)
	f.exit(nil)
	return nil
}

func (f *fakeProcess) exit(err error) {
	f.once.Do(func() { f.waitCh <- err; close(f.waitCh) })
}

// Only the external RPC/process boundary is replaced: admission and worker
// ownership run through the real manager. Close interrupts blocked RPC calls.
type lifecycleRPC struct {
	closed    chan struct{}
	closeGate <-chan struct{}
	closeOnce sync.Once
	proc      *fakeProcess
	add       func() (arigo.GID, error)
	options   *arigo.Options
	status    func(string) (arigo.Status, error)
	remove    func(string) error
	adds      atomic.Int64
	completed atomic.Int64
}

func (r *lifecycleRPC) AddURI(_ []string, options *arigo.Options) (arigo.GID, error) {
	r.adds.Add(1)
	r.options = options
	defer r.completed.Add(1)
	if r.add != nil {
		return r.add()
	}
	return arigo.GID{GID: "owned-gid"}, nil
}
func (r *lifecycleRPC) TellStatus(gid string, _ ...string) (arigo.Status, error) {
	if r.status != nil {
		return r.status(gid)
	}
	return arigo.Status{GID: gid, Status: "active"}, nil
}
func (r *lifecycleRPC) ForceRemove(gid string) error {
	if r.remove != nil {
		return r.remove(gid)
	}
	return nil
}
func (r *lifecycleRPC) GetVersion() (arigo.VersionInfo, error) {
	return arigo.VersionInfo{Version: "1"}, nil
}
func (r *lifecycleRPC) Shutdown() error { return r.proc.Kill() }
func (r *lifecycleRPC) Close() error {
	r.closeOnce.Do(func() {
		if r.closeGate != nil {
			<-r.closeGate
		}
		close(r.closed)
	})
	return nil
}

func lifecycleRequest(t *testing.T) models.ManagedDownloadRequest {
	t.Helper()
	return models.ManagedDownloadRequest{URL: "https://example.com/file", Dir: t.TempDir(), Filename: "file"}
}

func runningManager(t *testing.T, r *lifecycleRPC) *Manager {
	t.Helper()
	m := NewManager("definitely-missing-aria2c-binary")
	r.closed = make(chan struct{})
	r.proc = newFakeProcess()
	waitDone := make(chan error, 1)
	m.rpc, m.process, m.waitDone = r, r.proc, waitDone
	m.mu.Lock()
	m.wg.Go(func() { m.watchProcess(r.proc, waitDone) })
	m.mu.Unlock()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.Shutdown(ctx); err != nil {
			t.Errorf("cleanup shutdown: %v", err)
		}
	})
	return m
}

func expiredContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	t.Cleanup(cancel)
	return ctx
}

func blockedStart(t *testing.T) (*Manager, *lifecycleRPC, func(), <-chan error) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	r := &lifecycleRPC{}
	r.add = func() (arigo.GID, error) { close(entered); <-r.closed; <-release; return arigo.GID{}, io.EOF }
	m := runningManager(t, r)
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	req := lifecycleRequest(t)
	result := make(chan error, 1)
	go func() {
		_, err := m.StartDownload(t.Context(), req)
		result <- err
	}()
	select {
	case <-entered:
	case err := <-result:
		t.Fatalf("start returned before reaching the add gate: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("start did not reach the add gate")
	}
	return m, r, unblock, result
}

func TestStartRacingWithShutdown(t *testing.T) {
	m, _, release, result := blockedStart(t)
	firstCloseErr := m.Shutdown(expiredContext(t))
	release()
	if !errors.Is(firstCloseErr, context.DeadlineExceeded) {
		t.Fatal(firstCloseErr)
	}
	_, startErr := m.StartDownload(t.Context(), models.ManagedDownloadRequest{})
	if !errors.Is(startErr, download.ErrClosed) {
		t.Fatalf("late start: %v", startErr)
	}
	<-result
	if err := m.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentShutdown(t *testing.T) {
	m, r, release, result := blockedStart(t)
	const callers = 8
	results := make(chan error, callers)
	ctx := expiredContext(t)
	for range callers {
		go func() { results <- m.Shutdown(ctx) }()
	}
	for range callers {
		if err := <-results; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("shutdown did not wait for admitted start: %v", err)
		}
	}
	for range callers {
		go func() { results <- m.Shutdown(t.Context()) }()
	}
	release()
	for range callers {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	acceptedWorkers, completedWorkers := r.adds.Load(), r.completed.Load()
	if acceptedWorkers != completedWorkers {
		t.Fatal("shutdown left admitted work")
	}
	<-result
}

func TestShutdownDeadlineCanBeRetried(t *testing.T) {
	m, _, release, result := blockedStart(t)
	firstCloseErr := m.Shutdown(expiredContext(t))
	if !errors.Is(firstCloseErr, context.DeadlineExceeded) {
		release()
		t.Fatal(firstCloseErr)
	}
	_, startErr := m.StartDownload(t.Context(), models.ManagedDownloadRequest{})
	release()
	<-result
	secondCloseErr := m.Shutdown(t.Context())
	if secondCloseErr != nil {
		t.Fatal(secondCloseErr)
	}
	if !errors.Is(startErr, download.ErrClosed) {
		t.Fatalf("late start: %v", startErr)
	}
}

func TestTransferContextCancelsOwnedGID(t *testing.T) {
	removed := make(chan string, 1)
	confirmed := make(chan struct{})
	var canceled atomic.Bool
	r := &lifecycleRPC{
		remove: func(gid string) error { removed <- gid; canceled.Store(true); return nil },
		status: func(gid string) (arigo.Status, error) {
			if canceled.Load() {
				<-confirmed
				return arigo.Status{GID: gid, Status: "removed"}, nil
			}
			return arigo.Status{GID: gid, Status: "active"}, nil
		},
	}
	m := runningManager(t, r)
	ctx, cancel := context.WithCancel(t.Context())
	started, err := m.StartDownload(ctx, lifecycleRequest(t))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case gid := <-removed:
		if gid != "owned-gid" || started.GID != gid {
			t.Fatalf("removed wrong transfer: %q, start=%+v", gid, started)
		}
	case <-time.After(time.Second):
		close(confirmed)
		t.Fatal("transfer cancellation did not remove owned GID")
	}
	// Cancellation is not complete while the backend still cannot confirm stop.
	err = m.Shutdown(expiredContext(t))
	close(confirmed)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown escaped cancellation confirmation: %v", err)
	}
	if err := m.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type statusWaitContext struct {
	context.Context
	waiting func()
}

func (ctx statusWaitContext) Done() <-chan struct{} {
	ctx.waiting()
	return ctx.Context.Done()
}

func TestStatusWaiterWakesOnConfirmedRemoval(t *testing.T) {
	queried, waiting := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	r := &lifecycleRPC{}
	r.status = func(gid string) (arigo.Status, error) {
		if calls.Add(1) == 1 {
			close(queried)
			<-r.closed
			return arigo.Status{}, io.ErrClosedPipe
		}
		return arigo.Status{GID: gid, Status: "removed"}, nil
	}
	m := runningManager(t, r)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, err := m.StartDownload(ctx, lifecycleRequest(t))
	if err != nil {
		t.Fatal(err)
	}
	deadline, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	waiter := statusWaitContext{Context: deadline, waiting: sync.OnceFunc(func() { close(waiting) })}
	result := make(chan error, 1)
	go func() {
		d, err := m.DownloadStatus(waiter, started.GID)
		if err == nil && d.Status != models.ManagedDownloadStatusRemoved {
			err = fmt.Errorf("status = %v, want removed", d)
		}
		result <- err
	}()
	for _, ready := range []<-chan struct{}{queried, waiting} {
		select {
		case <-ready:
		case <-deadline.Done():
			t.Fatal("status waiter did not join the stalled query")
		}
	}
	cancel()
	if err := <-result; err != nil {
		t.Fatalf("status waiter did not get confirmed removal before transport interruption: %v", err)
	}
}

func TestAdmittedGIDSurvivesStatusError(t *testing.T) {
	r := &lifecycleRPC{status: func(string) (arigo.Status, error) { return arigo.Status{}, io.EOF }}
	m := runningManager(t, r)
	dir := t.TempDir()
	started, err := m.StartDownload(t.Context(), models.ManagedDownloadRequest{URL: "https://example.com/file", Filename: "file", Dir: dir})
	if err != nil || started.GID != "owned-gid" || started.Status != models.ManagedDownloadStatusWaiting || started.Filename != "file" || started.Directory != dir {
		t.Fatalf("admitted identity lost: %+v, %v", started, err)
	}
	_, err = m.DownloadStatus(t.Context(), started.GID)
	if err == nil || errors.Is(err, download.ErrBackendLost) {
		t.Fatalf("observation error confused with termination: %v", err)
	}
}

func TestUncertainAddURIClosesAdmission(t *testing.T) {
	r := &lifecycleRPC{add: func() (arigo.GID, error) { return arigo.GID{}, io.EOF }}
	m := runningManager(t, r)
	_, err := m.StartDownload(t.Context(), lifecycleRequest(t))
	if !errors.Is(err, download.ErrUncertainStart) {
		t.Fatalf("ambiguous start: %v", err)
	}
	_, err = m.StartDownload(t.Context(), models.ManagedDownloadRequest{})
	if !errors.Is(err, download.ErrClosed) || r.adds.Load() != 1 {
		t.Fatalf("uncertain start allowed duplicate: %v, adds=%d", err, r.adds.Load())
	}
	if err := m.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !r.proc.killed.Load() {
		t.Fatal("uncertain backend still running")
	}
}

func TestStartExplicitRejectionKeepsAdmission(t *testing.T) {
	r := &lifecycleRPC{add: func() (arigo.GID, error) { return arigo.GID{}, rpc2.ServerError("rejected") }}
	req := lifecycleRequest(t)
	m := runningManager(t, r)
	for range 2 {
		_, err := m.StartDownload(t.Context(), req)
		if err == nil || errors.Is(err, download.ErrClosed) || errors.Is(err, download.ErrUncertainStart) {
			t.Fatalf("explicit rejection: %v", err)
		}
	}
	if r.adds.Load() != 2 {
		t.Fatal("rejection closed admission")
	}
}

func TestStartShutdownInterruptsStartupDial(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(binary)
	proc := newFakeProcess()
	m.makeProcess = func(string, []string) (process, error) { return proc, nil }
	m.choosePort = func() (int, error) { return 6800, nil }
	m.makeSecret = func() (string, error) { return "secret", nil }
	entered, interrupted := make(chan struct{}), make(chan struct{})
	m.dial = func(ctx context.Context, _, _ string) (rpcClient, error) {
		close(entered)
		<-ctx.Done()
		close(interrupted)
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := m.StartDownload(ctx, models.ManagedDownloadRequest{}); result <- err }()
	<-entered
	if err := m.Shutdown(expiredContext(t)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	select {
	case <-interrupted:
	case <-time.After(time.Second):
		cancel()
		<-result
		_ = m.Shutdown(t.Context())
		t.Fatal("shutdown did not cancel startup dial")
	}
	<-result
	if err := m.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type gatedReadinessRPC struct {
	fakeRPCClient
	version func() (arigo.VersionInfo, error)
}

func (r *gatedReadinessRPC) GetVersion() (arigo.VersionInfo, error) { return r.version() }

func TestStartupCancellationReapsProcessWithRPCBlocked(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(binary)
	proc := newFakeProcess()
	m.makeProcess = func(string, []string) (process, error) { return proc, nil }
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	rpc := &gatedReadinessRPC{version: func() (arigo.VersionInfo, error) {
		close(entered)
		<-release
		return arigo.VersionInfo{}, io.ErrClosedPipe
	}}
	m.dial = func(context.Context, string, string) (rpcClient, error) { return rpc, nil }
	t.Cleanup(func() {
		unblock()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := m.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := m.StartDownload(ctx, models.ManagedDownloadRequest{}); result <- err }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("startup did not reach the blocked readiness RPC")
	}
	m.mu.Lock()
	reaped := m.waitDone
	m.mu.Unlock()
	cancel()
	select {
	case <-reaped:
	case <-time.After(time.Second):
		t.Fatal("startup could not reap the process with RPC blocked")
	}
	unblock()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestTransferContextCanceledDuringAddIsUncertain(t *testing.T) {
	entered := make(chan struct{})
	r := &lifecycleRPC{}
	r.add = func() (arigo.GID, error) { close(entered); <-r.closed; return arigo.GID{}, io.EOF }
	m := runningManager(t, r)
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	req := lifecycleRequest(t)
	go func() { _, err := m.StartDownload(ctx, req); result <- err }()
	<-entered
	cancel()
	if err := <-result; !errors.Is(err, download.ErrUncertainStart) {
		t.Fatalf("canceled ambiguous add: %v", err)
	}
	if err := m.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestStartConfirmedProcessExitIsBackendLost(t *testing.T) {
	for _, want := range []arigo.DownloadStatus{"active", "complete", "error"} {
		t.Run(string(want), func(t *testing.T) {
			rpcRelease := make(chan struct{})
			defer close(rpcRelease)
			r := &lifecycleRPC{closeGate: rpcRelease}
			r.status = func(gid string) (arigo.Status, error) {
				if want == "complete" {
					if err := os.WriteFile(filepath.Join(r.options.Dir, r.options.Out), []byte("published"), 0o600); err != nil {
						return arigo.Status{}, err
					}
				}
				return arigo.Status{GID: gid, Status: want}, nil
			}
			m := runningManager(t, r)
			started, err := m.StartDownload(t.Context(), lifecycleRequest(t))
			if err != nil {
				t.Fatal(err)
			}
			before, err := m.DownloadStatus(t.Context(), started.GID)
			if err != nil || before.Status != models.ManagedDownloadStatus(want) {
				t.Fatal(before, err)
			}
			m.mu.Lock()
			waitDone := m.waitDone
			m.mu.Unlock()
			exitErr := errors.New("aria2 crashed")
			r.proc.exit(exitErr)
			select {
			case <-waitDone:
			case <-time.After(time.Second):
				t.Fatal("process reaping was held up by the RPC transport")
			}
			after, err := m.DownloadStatus(t.Context(), started.GID)
			if !errors.Is(err, download.ErrBackendLost) || !errors.Is(err, ErrProcessExited) || !errors.Is(err, exitErr) {
				t.Fatalf("confirmed termination cause lost: %v", err)
			}
			if before.IsTerminal() && after != before {
				t.Fatalf("terminal cache changed: before=%+v after=%+v", before, after)
			}
			_, err = m.StartDownload(t.Context(), models.ManagedDownloadRequest{})
			if !errors.Is(err, download.ErrBackendLost) || !errors.Is(err, exitErr) {
				t.Fatalf("restarted lost backend or dropped its exit cause: %v", err)
			}
		})
	}
}

type gatedPublication struct {
	stagedDestination
	beforePublish func()
}

func (g gatedPublication) Publish(ctx context.Context) error {
	g.beforePublish()
	return g.stagedDestination.Publish(ctx)
}

func TestProcessExitAndPublicationShareOneVerdict(t *testing.T) {
	for _, tc := range []struct {
		name         string
		publishFirst bool
	}{
		{name: "process loss prevents late publication"},
		{name: "claimed publication survives process loss", publishFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				queried, allowStatus := make(chan struct{}), make(chan struct{})
				publishing, allowPublish := make(chan struct{}), make(chan struct{})
				releaseStatus := sync.OnceFunc(func() { close(allowStatus) })
				releasePublish := sync.OnceFunc(func() { close(allowPublish) })
				defer releaseStatus()
				defer releasePublish()
				r := &lifecycleRPC{status: func(gid string) (arigo.Status, error) {
					close(queried)
					<-allowStatus // Simulate a result already in flight when the process exits.
					return arigo.Status{GID: gid, Status: "complete"}, nil
				}}
				m := runningManager(t, r)
				started, err := m.StartDownload(t.Context(), lifecycleRequest(t))
				if err != nil {
					t.Fatal(err)
				}
				staged := filepath.Join(r.options.Dir, r.options.Out)
				if err := os.WriteFile(staged, []byte("downloaded"), 0o600); err != nil {
					t.Fatal(err)
				}
				m.mu.Lock()
				transfer := m.transfers[started.GID]
				transfer.dest = gatedPublication{transfer.dest, func() {
					close(publishing)
					<-allowPublish
				}}
				reaped := m.waitDone
				m.mu.Unlock()

				type result struct {
					status models.ManagedDownload
					err    error
				}
				poll := func() <-chan result {
					ch := make(chan result, 1)
					go func() {
						status, err := m.DownloadStatus(t.Context(), started.GID)
						ch <- result{status, err}
					}()
					return ch
				}
				first := poll()
				<-queried
				if tc.publishFirst {
					releaseStatus()
					<-publishing
				}
				exitErr := errors.New("aria2 crashed")
				r.proc.exit(exitErr)
				<-reaped
				<-r.closed

				// A waiter already in the RPC query and one arriving after
				// loss must agree; neither can declare loss ahead of a commit.
				second := poll()
				synctest.Wait()
				if tc.publishFirst {
					for _, ch := range []<-chan result{first, second} {
						select {
						case got := <-ch:
							t.Fatalf("status returned before publication resolved: %+v", got)
						default:
						}
					}
					if _, err := os.Stat(staged); err != nil {
						t.Fatalf("watcher cleaned an in-flight publication: %v", err)
					}
					releasePublish()
				}
				for _, ch := range []<-chan result{first, second} {
					got := <-ch
					if !errors.Is(got.err, download.ErrBackendLost) || !errors.Is(got.err, exitErr) ||
						got.status.IsComplete() != tc.publishFirst {
						t.Fatalf("process loss verdict: status=%+v, err=%v", got.status, got.err)
					}
				}
				releaseStatus()
				synctest.Wait()
				if !tc.publishFirst {
					select {
					case <-publishing:
						t.Fatal("late RPC result reached publication after process loss")
					default:
					}
				}
				if _, err := os.Stat(r.options.Dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("staged download was not cleaned: %v", err)
				}
				payload, err := os.ReadFile(started.FilePath)
				if tc.publishFirst {
					if err != nil || string(payload) != "downloaded" {
						t.Fatalf("published payload = %q, err = %v", payload, err)
					}
				} else if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("process loss left a published file: %v", err)
				}
			})
		})
	}
}

func TestCoordinatorPublishesAdmissionBeforeAria2Progress(t *testing.T) {
	queried, release := make(chan string, 1), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	r := &lifecycleRPC{status: func(gid string) (arigo.Status, error) {
		queried <- gid
		<-release
		return arigo.Status{GID: gid, Status: "active", CompletedLength: 7}, nil
	}}
	m := runningManager(t, r)
	c := app.NewDownloadCoordinator(t.Context(), m, t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	first, err := c.Start(ctx, "url", "one")
	if err != nil || first.Snapshot.Download.Status != models.ManagedDownloadStatusWaiting {
		t.Fatal(first, err)
	}
	current, ok := c.Current()
	if !ok || current.Ref != first.Snapshot.Ref || current.Ref.GID != "owned-gid" {
		t.Fatal(current)
	}
	type result struct {
		snapshot app.DownloadSnapshot
		err      error
	}
	progress := make(chan result, 1)
	go func() {
		s, err := c.Status(ctx, current.Ref)
		progress <- result{s, err}
	}()
	select {
	case gid := <-queried:
		if gid != current.Ref.GID {
			t.Fatal(gid)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	reused, err := c.Start(ctx, "other-url", "two")
	if err != nil || !reused.Reused || reused.Snapshot.Ref != current.Ref || r.adds.Load() != 1 {
		t.Fatal(reused, err)
	}
	resume()
	observed := <-progress
	if observed.err != nil || observed.snapshot.Ref != current.Ref || observed.snapshot.Download.CompletedLength != 7 {
		t.Fatal(observed)
	}
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAria2PublishesOnlyTheCompletedStagedFile(t *testing.T) {
	for _, tc := range []struct {
		name, terminal, want string
		replace, cancel      bool
	}{
		{name: "late collision", terminal: "complete", want: "old"},
		{name: "confirmed replacement", terminal: "complete", replace: true, want: "new"},
		{name: "failed replacement", terminal: "error", replace: true, want: "old"},
		{name: "canceled before publication", terminal: "complete", replace: true, cancel: true, want: "old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			r := &lifecycleRPC{}
			ready := make(chan struct{})
			r.status = func(gid string) (arigo.Status, error) {
				select {
				case <-ready:
				case <-r.closed:
					return arigo.Status{}, io.ErrClosedPipe
				}
				return arigo.Status{GID: gid, Status: arigo.DownloadStatus(tc.terminal),
					Dir: r.options.Dir, Files: []arigo.File{{Path: filepath.Join(r.options.Dir, r.options.Out)}}}, nil
			}
			m := runningManager(t, r)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			final := filepath.Join(dir, "file")
			d, err := m.StartDownload(ctx, models.ManagedDownloadRequest{URL: "url", Dir: dir, Filename: "file", Replace: tc.replace})
			if err != nil || d.FilePath != final {
				t.Fatal(d, err)
			}
			staged := filepath.Join(r.options.Dir, r.options.Out)
			if staged == final || filepath.Dir(r.options.Dir) != dir || r.options.Continue {
				t.Fatalf("aria2 options: %+v", r.options)
			}
			for path, contents := range map[string]string{final: "old", staged: "new", staged + ".aria2": "control"} {
				if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.cancel {
				cancel()
			}
			close(ready)
			var wg sync.WaitGroup
			for range 4 {
				wg.Go(func() {
					status, err := m.DownloadStatus(t.Context(), d.GID)
					if err != nil || !status.IsTerminal() || status.IsComplete() != (tc.want == "new") ||
						status.FilePath != final || status.Directory != dir || status.Filename != "file" {
						t.Errorf("status=%+v err=%v", status, err)
					}
				})
			}
			wg.Wait()
			if err := m.Shutdown(t.Context()); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(final)
			if err != nil || string(got) != tc.want {
				t.Fatalf("got %q (%v), want %q", got, err, tc.want)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatal(entries, err)
			}
		})
	}
}

func TestAria2PublishesWithoutStatusCaller(t *testing.T) {
	dir := t.TempDir()
	r := &lifecycleRPC{}
	r.status = func(gid string) (arigo.Status, error) {
		err := os.WriteFile(filepath.Join(r.options.Dir, r.options.Out), []byte("downloaded"), 0o600)
		return arigo.Status{GID: gid, Status: "complete"}, err
	}
	m := runningManager(t, r)
	d, err := m.StartDownload(t.Context(), models.ManagedDownloadRequest{URL: "url", Dir: dir, Filename: "chosen"})
	if err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(dir, "chosen")
	select {
	case <-m.transfers[d.GID].finished:
	case <-time.After(5 * time.Second):
		t.Fatal("backend did not publish without a status caller")
	}
	b, err := os.ReadFile(final)
	if d.FilePath != final || err != nil || string(b) != "downloaded" {
		t.Fatal(d, string(b), err)
	}
}

type gatedKill struct {
	*fakeProcess
	kill func() error
}

func (p *gatedKill) Kill() error { return p.kill() }

type gatedClose struct {
	*fakeRPCClient
	close func() error
}

func (r *gatedClose) Close() error { return r.close() }

func TestShutdownWaitersHaveIndependentDeadlinesDuringInterruption(t *testing.T) {
	for _, phase := range []string{"Kill", "Close"} {
		t.Run(phase, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			gate := sync.OnceFunc(func() { close(entered); <-release })
			var kills, closes atomic.Int32
			proc := &gatedKill{fakeProcess: newFakeProcess()}
			proc.kill = func() error {
				kills.Add(1)
				if phase == "Kill" {
					gate()
				}
				return proc.fakeProcess.Kill()
			}
			rpc := &gatedClose{fakeRPCClient: &fakeRPCClient{}, close: func() error {
				closes.Add(1)
				if phase == "Close" {
					gate()
				}
				return nil
			}}
			m := NewManager("")
			reaped := make(chan error, 1)
			m.process, m.rpc, m.waitDone = proc, rpc, reaped
			m.wg.Go(func() { m.watchProcess(proc, reaped) })
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			first := make(chan error, 1)
			go func() { first <- m.Shutdown(ctx) }()
			<-entered
			select {
			case err := <-first:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("caller blocked in resource interruption")
			}
			if _, err := m.StartDownload(t.Context(), models.ManagedDownloadRequest{}); !errors.Is(err, download.ErrClosed) {
				t.Fatal("admission still open", err)
			}
			second := make(chan error, 1)
			go func() { second <- m.Shutdown(t.Context()) }()
			unblock()
			if err := <-second; err != nil || kills.Load() != 1 || closes.Load() != 1 {
				t.Fatal(err, kills.Load(), closes.Load())
			}
		})
	}
}
