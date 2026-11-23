package radio

import (
	"bytes"
	"io"
)

const (
	id3v2HeaderLen = 10
	id3v1Len       = 128
)

// tagStripper срезает ID3v2 в начале и ID3v1 в конце mp3, чтобы треки
// склеивались в один поток без мусора между кадрами. Последние 128 байт
// придерживает, пока не увидит EOF: только тогда ясно, тег это или звук.
type tagStripper struct {
	r       io.Reader
	started bool
	eof     bool
	buf     []byte
	scratch []byte
}

func stripTags(r io.Reader) io.Reader {
	return &tagStripper{r: r, scratch: make([]byte, 32<<10)}
}

func (t *tagStripper) Read(p []byte) (int, error) {
	if !t.started {
		t.started = true
		if err := t.skipID3v2(); err != nil {
			return 0, err
		}
	}
	for !t.eof && len(t.buf) <= id3v1Len {
		n, err := t.r.Read(t.scratch)
		t.buf = append(t.buf, t.scratch[:n]...)
		if err == io.EOF {
			t.eof = true
			if l := len(t.buf); l >= id3v1Len && bytes.HasPrefix(t.buf[l-id3v1Len:], []byte("TAG")) {
				t.buf = t.buf[:l-id3v1Len]
			}
		} else if err != nil {
			return 0, err
		}
	}
	avail := len(t.buf)
	if !t.eof {
		avail -= id3v1Len
	}
	if avail == 0 {
		return 0, io.EOF
	}
	n := copy(p, t.buf[:avail])
	t.buf = t.buf[n:]
	return n, nil
}

func (t *tagStripper) skipID3v2() error {
	h := make([]byte, id3v2HeaderLen)
	n, err := io.ReadFull(t.r, h)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		t.buf, t.eof = h[:n], true
		return nil
	}
	if err != nil {
		return err
	}
	if string(h[:3]) != "ID3" {
		t.buf = h
		return nil
	}
	size := int64(h[6]&0x7f)<<21 | int64(h[7]&0x7f)<<14 | int64(h[8]&0x7f)<<7 | int64(h[9]&0x7f)
	if h[5]&0x10 != 0 { // футер
		size += id3v2HeaderLen
	}
	_, err = io.CopyN(io.Discard, t.r, size)
	if err == io.EOF {
		t.eof = true
		return nil
	}
	return err
}
