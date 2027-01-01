package cpbackup

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

// A backup file is a header, then the bundle in chunks, each sealed with
// AES-256-GCM. The key comes from X25519 between a one-off key, whose public
// half is in the header, and the recovery key. Each chunk's nonce counts the
// chunks and marks the last one, so chunks cannot be reordered, dropped or
// cut off unnoticed.
const (
	magic     = "dokforge-cpbk-v1\n"
	idLen     = 8
	headerLen = len(magic) + idLen + 32
	chunkSize = 64 << 10
	overhead  = 16
)

// ErrWrongKey is a backup made for another recovery key.
type ErrWrongKey struct{ Want, Have string }

func (e ErrWrongKey) Error() string {
	return fmt.Sprintf("this backup was made for recovery key %s, not this one (%s): use the key shown when that backup's key was made", e.Want, e.Have)
}

func streamKey(shared, ephemeral, recipient []byte) (cipher.AEAD, error) {
	salt := append(append([]byte{}, ephemeral...), recipient...)
	key, err := hkdf.Key(sha256.New, shared, salt, "dokforge control-plane backup v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func nonce(n uint64, last bool) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint64(b[3:11], n)
	if last {
		b[11] = 1
	}
	return b
}

// Encrypt returns a writer that encrypts what is written to it, for the
// recovery key whose public half is given, onto w. Close it to finish.
func Encrypt(w io.Writer, public []byte) (io.WriteCloser, error) {
	recipient, err := ecdh.X25519().NewPublicKey(public)
	if err != nil {
		return nil, fmt.Errorf("the recovery key's public half: %w", err)
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := eph.ECDH(recipient)
	if err != nil {
		return nil, err
	}
	a, err := streamKey(shared, eph.PublicKey().Bytes(), public)
	if err != nil {
		return nil, err
	}
	id, _ := hex.DecodeString(KeyID(public))
	header := append(append([]byte(magic), id...), eph.PublicKey().Bytes()...)
	if _, err := w.Write(header); err != nil {
		return nil, err
	}
	return &encrypter{w: w, a: a, aad: header}, nil
}

type encrypter struct {
	w      io.Writer
	a      cipher.AEAD
	aad    []byte
	buf    []byte
	n      uint64
	closed bool
}

func (e *encrypter) Write(p []byte) (int, error) {
	if e.closed {
		return 0, errors.New("write to a closed backup")
	}
	e.buf = append(e.buf, p...)
	// Keep at least one byte back: the last chunk is sealed on Close.
	for len(e.buf) > chunkSize {
		if err := e.seal(e.buf[:chunkSize], false); err != nil {
			return 0, err
		}
		e.buf = append(e.buf[:0], e.buf[chunkSize:]...)
	}
	return len(p), nil
}

func (e *encrypter) seal(plain []byte, last bool) error {
	out := e.a.Seal(make([]byte, 4, 4+len(plain)+overhead), nonce(e.n, last), plain, e.aad)
	binary.BigEndian.PutUint32(out, uint32(len(out)-4))
	e.n++
	_, err := e.w.Write(out)
	return err
}

func (e *encrypter) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	return e.seal(e.buf, true)
}

// Decrypt returns a reader of what Encrypt was given, checking each chunk.
// It fails if the backup is for another key, was changed, or is cut short.
func Decrypt(r io.Reader, k RecoveryKey) (io.Reader, error) {
	header := make([]byte, headerLen)
	if _, err := io.ReadFull(r, header); err != nil || !bytes.HasPrefix(header, []byte(magic)) {
		return nil, errors.New("this is not a DokForge control-plane backup")
	}
	if id := hex.EncodeToString(header[len(magic) : len(magic)+idLen]); id != k.ID() {
		return nil, ErrWrongKey{Want: id, Have: k.ID()}
	}
	ephBytes := header[len(magic)+idLen:]
	eph, err := ecdh.X25519().NewPublicKey(ephBytes)
	if err != nil {
		return nil, errors.New("the backup's header is damaged")
	}
	shared, err := k.priv.ECDH(eph)
	if err != nil {
		return nil, err
	}
	a, err := streamKey(shared, ephBytes, k.Public())
	if err != nil {
		return nil, err
	}
	return &decrypter{r: r, a: a, aad: header}, nil
}

type decrypter struct {
	r    io.Reader
	a    cipher.AEAD
	aad  []byte
	n    uint64
	out  []byte
	done bool
}

var errDamaged = errors.New("the backup is damaged or was changed")

func (d *decrypter) Read(p []byte) (int, error) {
	for len(d.out) == 0 {
		if d.done {
			return 0, io.EOF
		}
		if err := d.next(); err != nil {
			return 0, err
		}
	}
	n := copy(p, d.out)
	d.out = d.out[n:]
	return n, nil
}

func (d *decrypter) next() error {
	var size [4]byte
	if _, err := io.ReadFull(d.r, size[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return errors.New("the backup is cut short")
		}
		return err
	}
	n := binary.BigEndian.Uint32(size[:])
	if n < overhead || n > chunkSize+overhead {
		return errDamaged
	}
	sealed := make([]byte, n)
	if _, err := io.ReadFull(d.r, sealed); err != nil {
		return errors.New("the backup is cut short")
	}
	// A failed Open clears its output, so neither may write over sealed.
	plain, err := d.a.Open(nil, nonce(d.n, false), sealed, d.aad)
	if err != nil {
		plain, err = d.a.Open(nil, nonce(d.n, true), sealed, d.aad)
		if err != nil {
			return errDamaged
		}
		d.done = true
		var extra [1]byte
		if _, err := io.ReadFull(d.r, extra[:]); err == nil {
			return errors.New("the backup has data after its end")
		}
	}
	d.n++
	d.out = plain
	return nil
}
