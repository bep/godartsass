// Copyright 2024 Bjørn Erik Pedersen
// SPDX-License-Identifier: MIT

package godartsass

import (
	"bufio"
	"encoding/binary"
	"io"
	"testing"
	"time"

	"github.com/bep/godartsass/v2/internal/embeddedsass"
	qt "github.com/frankban/quicktest"
	"google.golang.org/protobuf/proto"
)

type pipeConn struct {
	*bufio.Reader
	io.WriteCloser
	readCloser io.Closer
}

func (c pipeConn) Close() error {
	c.WriteCloser.Close()
	return c.readCloser.Close()
}

type fakeSassPeer struct {
	in  *bufio.Reader
	out io.Writer
}

func (p fakeSassPeer) read(c *qt.C) (uint32, *embeddedsass.InboundMessage) {
	l, err := binary.ReadUvarint(p.in)
	c.Assert(err, qt.IsNil)
	buf := make([]byte, l)
	_, err = io.ReadFull(p.in, buf)
	c.Assert(err, qt.IsNil)
	id, n := binary.Uvarint(buf)
	var msg embeddedsass.InboundMessage
	c.Assert(proto.Unmarshal(buf[n:], &msg), qt.IsNil)
	return uint32(id), &msg
}

func (p fakeSassPeer) write(c *qt.C, id uint32, msg *embeddedsass.OutboundMessage) {
	out, err := proto.Marshal(msg)
	c.Assert(err, qt.IsNil)
	b := binary.AppendUvarint(nil, uint64(id))
	b = append(binary.AppendUvarint(nil, uint64(len(b)+len(out))), append(b, out...)...)
	_, err = p.out.Write(b)
	c.Assert(err, qt.IsNil)
}

type stubImportResolver struct{}

func (stubImportResolver) CanonicalizeURL(url string) (string, error) {
	return "file:/" + url, nil
}

func (stubImportResolver) Load(url string) (Import, error) {
	return Import{Content: "a { color: red; }"}, nil
}

// The fake peer, like Dart Sass with full pipe buffers, writes several
// messages to stdout before it reads from stdin again.
// See https://github.com/bep/godartsass/issues/47
func TestNoDeadlockWhenPeerWritesBeforeReading(t *testing.T) {
	c := qt.New(t)

	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()

	opts := Options{Timeout: 5 * time.Second}
	c.Assert(opts.init(), qt.IsNil)
	tr := newTranspiler(opts, pipeConn{Reader: bufio.NewReader(stdoutR), WriteCloser: stdinW, readCloser: stdoutR})

	peerDone := make(chan struct{})
	go func() {
		defer close(peerDone)
		defer stdoutW.Close()
		p := fakeSassPeer{in: bufio.NewReader(stdinR), out: stdoutW}

		id, _ := p.read(c)
		p.write(c, id, &embeddedsass.OutboundMessage{
			Message: &embeddedsass.OutboundMessage_ImportRequest_{
				ImportRequest: &embeddedsass.OutboundMessage_ImportRequest{Id: 1, Url: "file:/foo"},
			},
		})
		p.write(c, id, &embeddedsass.OutboundMessage{
			Message: &embeddedsass.OutboundMessage_LogEvent_{
				LogEvent: &embeddedsass.OutboundMessage_LogEvent{Message: "warning"},
			},
		})

		_, msg := p.read(c)
		c.Check(msg.GetImportResponse().GetId(), qt.Equals, uint32(1))

		p.write(c, id, &embeddedsass.OutboundMessage{
			Message: &embeddedsass.OutboundMessage_CompileResponse_{
				CompileResponse: &embeddedsass.OutboundMessage_CompileResponse{
					Result: &embeddedsass.OutboundMessage_CompileResponse_Success{
						Success: &embeddedsass.OutboundMessage_CompileResponse_CompileSuccess{Css: "a{color:red}"},
					},
				},
			},
		})
	}()

	res, err := tr.Execute(Args{Source: `@import "foo";`, ImportResolver: stubImportResolver{}})
	c.Assert(err, qt.IsNil)
	c.Assert(res.CSS, qt.Equals, "a{color:red}")
	<-peerDone
	c.Assert(tr.conn.Close(), qt.IsNil)
}
