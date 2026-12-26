package gdrive

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"
)

var errSilent = errors.New("gdrive: the connection went silent")

// patient ends answers that stop arriving. Time in which nobody reads, such as
// a paused video, doesn't count.
type patient struct {
	next    http.RoundTripper
	silence time.Duration
}

func (p patient) RoundTrip(r *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(r.Context())
	resp, err := p.next.RoundTrip(r.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = &patientBody{resp.Body, p.silence, cancel}
	return resp, nil
}

type patientBody struct {
	io.ReadCloser
	silence time.Duration
	cancel  func()
}

func (b *patientBody) Read(into []byte) (int, error) {
	timer := time.AfterFunc(b.silence, b.cancel)
	n, err := b.ReadCloser.Read(into)
	if !timer.Stop() && err != nil && !errors.Is(err, io.EOF) {
		err = errSilent
	}
	return n, err
}

func (b *patientBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}
