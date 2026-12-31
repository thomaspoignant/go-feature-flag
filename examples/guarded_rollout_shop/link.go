package main

import (
	"io"
	"net"
	"sync"
)

// link is a TCP connection that can be cut: the packets are lost and nobody is told.
type link struct {
	listener net.Listener
	target   string

	mu     sync.Mutex
	healed *sync.Cond
	cut    bool
	conns  []net.Conn
}

func newLink(target string) (*link, error) {
	l, err := net.Listen("tcp", localhost+":0") //nolint:noctx // it returns at once
	if err != nil {
		return nil, err
	}
	out := &link{listener: l, target: target}
	out.healed = sync.NewCond(&out.mu)
	go out.accept()
	return out, nil
}

func (l *link) addr() string { return l.listener.Addr().String() }

func (l *link) accept() {
	for {
		in, err := l.listener.Accept()
		if err != nil {
			return
		}
		go l.connect(in)
	}
}

func (l *link) connect(in net.Conn) {
	l.wait()
	out, err := net.Dial("tcp", l.target) //nolint:noctx // local
	if err != nil {
		_ = in.Close()
		return
	}
	l.mu.Lock()
	l.conns = append(l.conns, in, out)
	l.mu.Unlock()
	go l.pipe(in, out)
	l.pipe(out, in)
}

func (l *link) pipe(to, from net.Conn) {
	defer func() { _, _ = to.Close(), from.Close() }()
	buffer := make([]byte, 32<<10)
	for {
		n, err := from.Read(buffer)
		l.wait()
		if n > 0 {
			if _, err := to.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// wait blocks while the link is cut.
func (l *link) wait() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for l.cut {
		l.healed.Wait()
	}
}

func (l *link) setCut(cut bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cut = cut
	l.healed.Broadcast()
}

func (l *link) close() {
	l.setCut(false)
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range append([]io.Closer{l.listener}, closers(l.conns)...) {
		_ = c.Close()
	}
}

func closers(conns []net.Conn) []io.Closer {
	out := make([]io.Closer, 0, len(conns))
	for _, c := range conns {
		out = append(out, c)
	}
	return out
}
