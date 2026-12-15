package drive

import (
	"io"
	"sync"
	"time"
)

type idleBody struct {
	body            io.ReadCloser
	mu              sync.Mutex
	timer           *time.Timer
	timeout         time.Duration
	expired, closed bool
	once            sync.Once
	closeErr        error
}

// WatchIdle ends a download that stops delivering for longer than timeout.
func WatchIdle(body io.ReadCloser, timeout time.Duration) io.ReadCloser { return watchIdle(body, timeout) }

func watchIdle(body io.ReadCloser, timeout time.Duration) *idleBody {
	value := &idleBody{body: body, timeout: timeout}
	value.mu.Lock()
	value.timer = time.AfterFunc(timeout, func() { value.mu.Lock(); value.expired = true; value.mu.Unlock(); value.Close() })
	value.mu.Unlock()
	return value
}
func (b *idleBody) Read(buffer []byte) (int, error) {
	n, err := b.body.Read(buffer)
	b.mu.Lock()
	expired := b.expired
	if n > 0 && !b.closed && !expired {
		b.timer.Reset(b.timeout)
	}
	b.mu.Unlock()
	if expired {
		return n, &Error{Code: "unavailable", Message: "Google Drive download stalled without bytes; retry the job."}
	}
	return n, err
}
func (b *idleBody) Close() error {
	b.once.Do(func() { b.mu.Lock(); b.closed = true; b.timer.Stop(); b.mu.Unlock(); b.closeErr = b.body.Close() })
	return b.closeErr
}
