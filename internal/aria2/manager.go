package aria2

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/cenkalti/rpc2"
	"github.com/cenkalti/rpc2/jsonrpc"
	"github.com/gorilla/websocket"
	"github.com/m4rii0/rdtui/internal/download"
	"github.com/m4rii0/rdtui/pkg/models"
	"github.com/siku2/arigo"
)

var (
	ErrBinaryNotFound = errors.New("aria2c binary not found")
	ErrNotRunning     = errors.New("managed aria2 is not running")
	ErrProcessExited  = errors.New("managed aria2 process exited")
)

const (
	defaultStartupTimeout      = 5 * time.Second
	defaultStartupPollInterval = 100 * time.Millisecond
	startAttempts              = 3
)

type rpcClient interface {
	AddURI([]string, *arigo.Options) (arigo.GID, error)
	TellStatus(string, ...string) (arigo.Status, error)
	ForceRemove(string) error
	GetVersion() (arigo.VersionInfo, error)
	Shutdown() error
	Close() error
}

type rpcDialFunc func(context.Context, string, string) (rpcClient, error)

type process interface {
	Start() error
	Wait() error
	Kill() error
}

type processFactory func(string, []string) (process, error)

// Startup failure and shutdown can race after Start succeeds. Both join the
// same process interruption; neither can consume it before the process exists.
type startedProcess struct {
	process
	stop func() error
}

func (p *startedProcess) Kill() error { return p.stop() }

type Manager struct {
	mu        sync.Mutex
	startMu   sync.Mutex // Serializes process startup, never metadata access.
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	closing   bool
	done      chan struct{}
	lost      bool
	transfers map[string]*transfer

	binaryPath string
	rpc        rpcClient
	process    process
	waitDone   chan error
	lastExit   error

	dial                rpcDialFunc
	makeProcess         processFactory
	choosePort          func() (int, error)
	makeSecret          func() (string, error)
	startupTimeout      time.Duration
	startupPollInterval time.Duration
}

type transfer struct {
	adding bool         // Protected by Manager.mu during admission.
	query  *statusQuery // Protected by Manager.mu; shared by the monitor and callers.

	ctx       context.Context
	req       models.ManagedDownloadRequest
	dest      *download.Destination
	cleanup   func()
	gid       string
	reaped    <-chan error
	uncertain bool

	// Concurrent observations can publish at most once and all see the same
	// terminal result, including a local failure to claim the destination.
	mu       sync.Mutex
	finished chan struct{}
	terminal *models.ManagedDownload
}

type statusQuery struct {
	done     chan struct{}
	download models.ManagedDownload
	err      error
}

func NewManager(binaryPath string) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		ctx: ctx, cancel: cancel, done: make(chan struct{}),
		transfers:           make(map[string]*transfer),
		binaryPath:          binaryPath,
		dial:                dialRPC,
		makeProcess:         newExecProcess,
		choosePort:          choosePort,
		makeSecret:          makeSecret,
		startupTimeout:      defaultStartupTimeout,
		startupPollInterval: defaultStartupPollInterval,
	}
}

func (m *Manager) StartDownload(ctx context.Context, req models.ManagedDownloadRequest) (models.ManagedDownload, error) {
	if err := ctx.Err(); err != nil {
		return models.ManagedDownload{}, err
	}
	type result struct {
		download models.ManagedDownload
		err      error
	}
	resultCh := make(chan result, 1)
	startDone := make(chan struct{})
	startCtx, cancelStart := context.WithCancel(ctx)
	t := &transfer{ctx: ctx, req: req, finished: make(chan struct{})}
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		cancelStart()
		return models.ManagedDownload{}, download.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		cancelStart()
		return models.ManagedDownload{}, err
	}
	// Both start and cancellation ownership are registered before closure can
	// observe the final task set. Neither worker performs I/O under mu.
	m.wg.Go(func() {
		defer cancelStart()
		d, err := m.startTransfer(startCtx, req, t)
		resultCh <- result{d, err}
		close(startDone)
	})
	m.wg.Go(func() {
		// In particular, manager cancellation must interrupt a startup dial,
		// which has no RPC connection available for Close yet.
		m.watchTransfer(t, startDone, cancelStart)
	})
	m.mu.Unlock()
	res := <-resultCh
	return res.download, res.err
}

func (m *Manager) startTransfer(ctx context.Context, req models.ManagedDownloadRequest, t *transfer) (models.ManagedDownload, error) {
	if err := m.ensureStarted(ctx); err != nil {
		return models.ManagedDownload{}, err
	}
	path := filepath.Join(req.Dir, req.Filename)
	dest, err := download.StageDestination(path, req.Replace)
	if err != nil {
		return models.ManagedDownload{}, fmt.Errorf("stage download: %w", err)
	}
	t.dest = dest
	t.cleanup = sync.OnceFunc(func() { _ = dest.Cleanup() })
	m.mu.Lock()
	rpc := m.rpc
	if m.closing {
		m.mu.Unlock()
		return models.ManagedDownload{}, download.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return models.ManagedDownload{}, err
	}
	t.adding = rpc != nil
	t.reaped = m.waitDone
	loss := m.backendLossLocked()
	m.mu.Unlock()
	if rpc == nil {
		if loss != nil {
			return models.ManagedDownload{}, loss
		}
		return models.ManagedDownload{}, ErrNotRunning
	}

	gid, err := rpc.AddURI([]string{req.URL}, buildOptions(dest.Path()))
	m.mu.Lock()
	t.adding = false
	t.gid = gid.GID
	if gid.GID != "" {
		m.transfers[gid.GID] = t
		if !m.closing {
			m.wg.Go(func() { m.monitorTransfer(t) })
		}
	}
	m.mu.Unlock()
	if gid.GID == "" {
		if _, rejected := errors.AsType[rpc2.ServerError](err); rejected {
			return models.ManagedDownload{}, fmt.Errorf("add download: %w", err)
		}
		// Once AddURI was attempted, a transport error cannot prove rejection.
		t.uncertain = true
		m.beginShutdown()
		return models.ManagedDownload{}, fmt.Errorf("%w: %v", download.ErrUncertainStart, err)
	}

	// Admission already succeeded. Observation failure must never lose its GID.
	return models.ManagedDownload{GID: gid.GID, URL: req.URL, Filename: req.Filename,
		Directory: req.Dir, FilePath: path, Status: models.ManagedDownloadStatusWaiting}, nil
}

// The backend owns publication even when the UI suspends or leaves the progress
// view. An outstanding UI poll and this monitor share the same RPC observation.
func (m *Manager) monitorTransfer(t *transfer) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			d, err := m.DownloadStatus(t.ctx, t.gid)
			if d.IsTerminal() || errors.Is(err, download.ErrBackendLost) || errors.Is(err, download.ErrClosed) {
				return
			}
		case <-t.finished:
			return
		case <-t.reaped:
			return
		case <-m.ctx.Done():
			return
		case <-t.ctx.Done():
			return
		}
	}
}

func (m *Manager) watchTransfer(t *transfer, startDone <-chan struct{}, cancelStart context.CancelFunc) {
	select {
	case <-t.ctx.Done():
		m.mu.Lock()
		if t.adding {
			// Cancellation during an unacknowledged add is itself uncertain.
			m.beginShutdownLocked()
		}
		m.mu.Unlock()
	case <-m.ctx.Done():
		cancelStart()
	case <-startDone:
	}
	<-startDone
	if t.cleanup == nil {
		return
	}
	defer t.cleanup()
	if t.gid == "" {
		if t.uncertain {
			<-t.reaped
		}
		return
	}
	select {
	case <-t.finished:
		return
	case <-t.reaped:
		return
	case <-m.ctx.Done():
		<-t.reaped
		return
	case <-t.ctx.Done():
	}
	// The coordinator releases a transfer context upon terminal observation.
	// That cancellation does not request another removal or status RPC.
	select {
	case <-t.finished:
		return
	default:
	}
	m.mu.Lock()
	rpc := m.rpc
	m.mu.Unlock()
	if rpc == nil {
		<-t.reaped
		return
	}
	removeErr := rpc.ForceRemove(t.gid)
	for {
		status, err := rpc.TellStatus(t.gid, statusKeys()...)
		if err == nil && t.observe(m.ctx, status).IsTerminal() {
			return
		}
		if err != nil || removeErr != nil {
			// A failed remove/confirmation cannot authorize an orphaned transfer.
			m.beginShutdown()
			<-t.reaped
			return
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-m.ctx.Done():
			timer.Stop()
			<-t.reaped
			return
		case <-timer.C:
		}
	}
}

func (t *transfer) observe(managerCtx context.Context, status arigo.Status) models.ManagedDownload {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.terminal != nil {
		return *t.terminal
	}
	d := models.ManagedDownload{
		GID: t.gid, URL: t.req.URL, Filename: t.req.Filename, Directory: t.req.Dir,
		FilePath:        filepath.Join(t.req.Dir, t.req.Filename),
		Status:          models.ManagedDownloadStatus(status.Status),
		TotalLength:     int64(status.TotalLength),
		CompletedLength: int64(status.CompletedLength),
		DownloadSpeed:   int64(status.DownloadSpeed),
		Connections:     int(status.Connections),
		ErrorMessage:    status.ErrorMessage,
	}
	if d.IsComplete() {
		if managerCtx.Err() != nil || t.ctx.Err() != nil {
			d.Status = models.ManagedDownloadStatusRemoved
		} else if err := t.dest.Publish(t.ctx); err != nil {
			d.Status, d.ErrorMessage = models.ManagedDownloadStatusError, err.Error()
		}
	}
	if d.IsTerminal() {
		t.cleanup()
		t.terminal = new(d)
		close(t.finished)
	}
	return d
}

func (m *Manager) DownloadStatus(ctx context.Context, gid string) (models.ManagedDownload, error) {
	if err := ctx.Err(); err != nil {
		return models.ManagedDownload{}, err
	}
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return models.ManagedDownload{}, download.ErrClosed
	}
	t := m.transfers[gid]
	if terminal, loss, ok := m.statusVerdictLocked(t); ok {
		m.mu.Unlock()
		return terminal, loss
	}
	rpc := m.rpc
	if rpc == nil {
		m.mu.Unlock()
		return models.ManagedDownload{}, ErrNotRunning
	}
	if t == nil {
		m.mu.Unlock()
		return models.ManagedDownload{}, fmt.Errorf("download not found: %s", gid)
	}
	query := t.query
	if query == nil {
		query = &statusQuery{done: make(chan struct{})}
		t.query = query
		m.wg.Go(func() {
			status, err := rpc.TellStatus(gid, statusKeys()...)
			if err != nil {
				query.err = fmt.Errorf("fetch download status: %w", err)
			} else {
				query.download = t.observe(m.ctx, status)
			}
			m.mu.Lock()
			t.query = nil
			close(query.done)
			m.mu.Unlock()
		})
	}
	m.mu.Unlock()
	var observed models.ManagedDownload
	var err error
	select {
	case <-query.done:
		observed, err = query.download, query.err
	case <-t.finished:
	case <-t.reaped:
	case <-ctx.Done():
		return models.ManagedDownload{}, ctx.Err()
	case <-m.ctx.Done():
		return models.ManagedDownload{}, download.ErrClosed
	}
	// The cancellation watcher can confirm removal independently of this RPC.
	// Recheck the terminal cache and backend health together, even if query.done
	// won the select after Close interrupted an outstanding request.
	m.mu.Lock()
	defer m.mu.Unlock()
	if terminal, loss, ok := m.statusVerdictLocked(t); ok {
		return terminal, loss
	}
	if m.closing {
		return models.ManagedDownload{}, download.ErrClosed
	}
	return observed, err
}

func (m *Manager) statusVerdictLocked(t *transfer) (models.ManagedDownload, error, bool) {
	loss := m.backendLossLocked()
	if t != nil {
		select {
		case <-t.finished:
			return *t.terminal, loss, true
		default:
		}
	}
	return models.ManagedDownload{}, loss, loss != nil
}

func (m *Manager) backendLossLocked() error {
	if !m.lost {
		return nil
	}
	if m.lastExit != nil {
		return fmt.Errorf("%w: %w: %w", download.ErrBackendLost, ErrProcessExited, m.lastExit)
	}
	return fmt.Errorf("%w: %w", download.ErrBackendLost, ErrProcessExited)
}

func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	m.beginShutdownLocked()
	m.mu.Unlock()
	select {
	case <-m.done:
		return nil
	default:
	}
	select {
	case <-m.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Called only under mu; every worker is registered before the one shared waiter.
func (m *Manager) beginShutdownLocked() {
	if m.closing {
		return
	}
	m.closing = true
	m.cancel()
	rpc, proc, waitDone := m.rpc, m.process, m.waitDone
	// The process is exclusively owned; transport interruption and process
	// termination must each proceed even if the other side is blocked.
	if proc != nil {
		m.wg.Go(func() {
			_ = proc.Kill()
			<-waitDone
		})
	}
	if rpc != nil {
		m.wg.Go(func() { _ = rpc.Close() })
	}
	go func() { m.wg.Wait(); close(m.done) }()
}

func (m *Manager) beginShutdown() {
	m.mu.Lock()
	m.beginShutdownLocked()
	m.mu.Unlock()
}

func (m *Manager) ensureStarted(ctx context.Context) error {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return download.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return err
	}
	if loss := m.backendLossLocked(); loss != nil {
		m.mu.Unlock()
		return loss
	}
	if m.rpc != nil && m.process != nil {
		m.mu.Unlock()
		return nil
	}
	binaryPath := m.binaryPath
	m.mu.Unlock()

	resolved, err := resolveBinaryPath(binaryPath)
	if err != nil {
		return err
	}

	var lastErr error
	for range startAttempts {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := m.ctx.Err(); err != nil {
			return download.ErrClosed
		}
		if err := m.startOnce(ctx, resolved); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	return lastErr
}

func (m *Manager) startOnce(ctx context.Context, binaryPath string) error {
	port, err := m.choosePort()
	if err != nil {
		return fmt.Errorf("choose rpc port: %w", err)
	}
	secret, err := m.makeSecret()
	if err != nil {
		return fmt.Errorf("generate rpc secret: %w", err)
	}

	proc, err := m.makeProcess(binaryPath, buildCommandArgs(port, secret))
	if err != nil {
		return fmt.Errorf("build aria2 process: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.ctx.Err() != nil {
		return download.ErrClosed
	}
	if err := proc.Start(); err != nil {
		return fmt.Errorf("start aria2c: %w", err)
	}
	proc = &startedProcess{process: proc, stop: sync.OnceValue(proc.Kill)}
	waitDone := make(chan error, 1)
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		_ = proc.Kill()
		_ = proc.Wait()
		return download.ErrClosed
	}
	m.process = proc
	m.waitDone = waitDone
	m.lastExit = nil
	m.wg.Go(func() { m.watchProcess(proc, waitDone) })
	m.mu.Unlock()
	if ctx.Err() != nil || m.ctx.Err() != nil {
		_ = proc.Kill()
		<-waitDone
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return download.ErrClosed
	}

	readyCtx, cancel := context.WithTimeout(ctx, m.startupTimeout)
	defer cancel()
	stopStartup := context.AfterFunc(readyCtx, func() { _ = proc.Kill() })
	defer stopStartup()
	rpc, err := m.waitForReady(readyCtx, websocketURL(port), secret, waitDone)
	if err != nil {
		_ = proc.Kill()
		<-waitDone
		return err
	}

	m.mu.Lock()
	if !stopStartup() || readyCtx.Err() != nil || m.closing || m.process != proc {
		err := readyCtx.Err()
		if m.closing {
			err = download.ErrClosed
		} else if err == nil {
			err = fmt.Errorf("wait for aria2 readiness: %w", ErrProcessExited)
		}
		m.mu.Unlock()
		_ = proc.Kill()
		<-waitDone
		_ = rpc.Close()
		return err
	}
	m.rpc = rpc
	m.mu.Unlock()
	return nil
}

func (m *Manager) watchProcess(proc process, waitDone chan error) {
	err := proc.Wait()
	var rpc rpcClient
	m.mu.Lock()
	if m.process == proc {
		rpc = m.rpc
		if rpc != nil && !m.closing {
			m.lost = true
		}
		if m.closing {
			// Shutdown captured the connection and owns its interruption.
			rpc = nil
		}
		m.rpc = nil
		m.process = nil
		m.waitDone = nil
		m.lastExit = err
	}
	m.mu.Unlock()
	waitDone <- err
	close(waitDone)
	if rpc != nil {
		_ = rpc.Close()
	}
}

func (m *Manager) waitForReady(ctx context.Context, wsURL string, secret string, waitDone <-chan error) (rpcClient, error) {
	ticker := time.NewTicker(m.startupPollInterval)
	defer ticker.Stop()

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		client, err := m.dial(ctx, wsURL, secret)
		if err == nil {
			checked, watcherDone := make(chan struct{}), make(chan struct{})
			m.mu.Lock()
			if m.closing {
				m.mu.Unlock()
				_ = client.Close()
				return nil, download.ErrClosed
			}
			closeClient := sync.OnceValue(client.Close)
			m.wg.Go(func() {
				defer close(watcherDone)
				select {
				case <-ctx.Done():
					_ = closeClient()
				case <-m.ctx.Done():
					_ = closeClient()
				case <-checked:
				}
			})
			m.mu.Unlock()
			_, versionErr := client.GetVersion()
			close(checked)
			<-watcherDone
			if versionErr == nil && ctx.Err() == nil && m.ctx.Err() == nil {
				return client, nil
			}
			_ = closeClient()
		}

		select {
		case err := <-waitDone:
			if err == nil {
				err = ErrProcessExited
			}
			return nil, fmt.Errorf("wait for aria2 readiness: %w", err)
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for aria2 readiness: %w", ctx.Err())
		case <-m.ctx.Done():
			return nil, download.ErrClosed
		case <-ticker.C:
		}
	}
}

func buildCommandArgs(port int, secret string) []string {
	return []string{
		"--enable-rpc=true",
		"--rpc-listen-all=false",
		fmt.Sprintf("--rpc-listen-port=%d", port),
		"--rpc-secret=" + secret,
		"--no-conf=true",
		"--follow-torrent=false",
		"--follow-metalink=false",
		"--quiet=true",
		"--download-result=hide",
		"--console-log-level=error",
	}
}

func buildOptions(staged string) *arigo.Options {
	return &arigo.Options{
		Dir:                    filepath.Dir(staged),
		Out:                    filepath.Base(staged),
		MaxConnectionPerServer: 16,
		Split:                  16,
		MinSplitSize:           "1M",
	}
}

func statusKeys() []string {
	return []string{
		"gid",
		"status",
		"totalLength",
		"completedLength",
		"downloadSpeed",
		"connections",
		"errorMessage",
	}
}

func websocketURL(port int) string {
	return fmt.Sprintf("ws://127.0.0.1:%d/jsonrpc", port)
}

func resolveBinaryPath(binaryPath string) (string, error) {
	if binaryPath == "" {
		binaryPath = "aria2c"
	}
	resolved, err := exec.LookPath(binaryPath)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrBinaryNotFound, binaryPath)
	}
	return resolved, nil
}

func choosePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = listener.Close() }()
	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return 0, errors.New("unexpected tcp address")
	}
	return addr.Port, nil
}

func makeSecret() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func dialRPC(ctx context.Context, url string, secret string) (rpcClient, error) {
	conn, _, err := (&websocket.Dialer{}).DialContext(ctx, url, nil)
	if err != nil {
		return nil, err
	}
	return newRPCAdapter(conn, secret), nil
}

func newRPCAdapter(conn *websocket.Conn, secret string) *rpcAdapter {
	// Keep arigo's RPC methods and the existing JSON codec, but not its wsrpc
	// wrapper: that wrapper flushes a mutable message writer from Close, racing
	// active writes and potentially returning without ever closing the socket.
	codec := jsonrpc.NewJSONCodec(&websocketStream{conn: conn})
	client := arigo.NewClient(rpc2.NewClientWithCodec(codec), secret)
	adapter := &rpcAdapter{client: client}
	adapter.wg.Go(client.Run)
	return adapter
}

// jsonrpc serializes writes; rpc2 runs one reader. Close touches neither's
// state, only the immutable connection, whose Close supports concurrent I/O.
type websocketStream struct {
	conn   *websocket.Conn
	reader io.Reader
}

func (s *websocketStream) Read(p []byte) (int, error) {
	for {
		if s.reader == nil {
			_, reader, err := s.conn.NextReader()
			if err != nil {
				return 0, err
			}
			s.reader = reader
		}
		n, err := s.reader.Read(p)
		if errors.Is(err, io.EOF) {
			s.reader = nil
			if n == 0 {
				continue
			}
			return n, nil
		}
		return n, err
	}
}

func (s *websocketStream) Write(p []byte) (int, error) {
	if err := s.conn.WriteMessage(websocket.TextMessage, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *websocketStream) Close() error { return s.conn.Close() }

type rpcAdapter struct {
	client    *arigo.Client
	closeOnce sync.Once
	closeErr  error
	wg        sync.WaitGroup
}

func (r *rpcAdapter) AddURI(uris []string, options *arigo.Options) (arigo.GID, error) {
	return r.client.AddURI(uris, options)
}

func (r *rpcAdapter) TellStatus(gid string, keys ...string) (arigo.Status, error) {
	return r.client.TellStatus(gid, keys...)
}

func (r *rpcAdapter) ForceRemove(gid string) error { return r.client.ForceRemove(gid) }

func (r *rpcAdapter) GetVersion() (arigo.VersionInfo, error) {
	return r.client.GetVersion()
}

func (r *rpcAdapter) Shutdown() error {
	return r.client.Shutdown()
}

func (r *rpcAdapter) Close() error {
	r.closeOnce.Do(func() {
		r.closeErr = r.client.Close()
		r.wg.Wait()
	})
	return r.closeErr
}
