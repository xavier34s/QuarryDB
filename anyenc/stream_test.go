package anyenc

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errBoom = errors.New("boom")

// sampleEncodings returns top-level encodings covering every type, escaped
// strings and keys, and a compressed object.
func sampleEncodings(t testing.TB) [][]byte {
	a := &Arena{}
	var encs [][]byte
	for _, js := range encDecData {
		encs = append(encs, MustParseJson(js).MarshalTo(nil))
	}
	doc := a.NewObject()
	doc.Set("", a.NewString("empty key"))
	doc.Set("nul\x00key", a.NewString("nul\x00value"))
	doc.Set("\x00lead", a.NewNull())
	doc.Set("\xfflead", a.NewTrue())
	doc.Set("bin", a.NewBinary([]byte{0, 1, 2, 0xff}))
	doc.Set("vec", a.NewVectorF32([]float32{1, 2, 3}))
	doc.Set("oid", a.NewObjectID(NewObjectID()))
	doc.Set("dt", a.NewDateTimeMillis(-1))
	doc.Set("text", a.NewString(strings.Repeat("compressible ", 40)))
	encs = append(encs, doc.MarshalTo(nil))
	compressed, _ := doc.MarshalCompressed(nil, nil)
	require.Equal(t, byte(TypeCompressedObjectS2), compressed[0])
	encs = append(encs, compressed)
	for _, v := range []*Value{
		a.NewString(""), a.NewString("\x00"), a.NewString("a\x00b"),
		a.NewBinary(nil), a.NewVectorF32([]float32{1}), a.NewObjectID(NewObjectID()), a.NewDateTimeMillis(0),
	} {
		encs = append(encs, v.MarshalTo(nil))
	}
	return encs
}

// readAll reads r to io.EOF and returns each value re-marshaled.
func readAll(t *testing.T, r *Reader) [][]byte {
	t.Helper()
	p := &Parser{}
	var got [][]byte
	for {
		v, err := r.Read(p)
		if err == io.EOF {
			return got
		}
		require.NoError(t, err)
		got = append(got, v.MarshalTo(nil))
	}
}

func decoded(encs [][]byte) [][]byte {
	out := make([][]byte, len(encs))
	for i, enc := range encs {
		out[i] = MustParse(enc).MarshalTo(nil)
	}
	return out
}

func TestReader_RoundTrip(t *testing.T) {
	a := &Arena{}
	big := a.NewObject()
	for i := range 2000 {
		big.Set(strings.Repeat("k", i%50)+string(rune('a'+i%26)), a.NewString(strings.Repeat("v\x00", i%40)))
	}
	encs := sampleEncodings(t)
	encs = append(encs,
		a.NewString(strings.Repeat("s\x00", 50_000)).MarshalTo(nil),
		a.NewBinary(bytes.Repeat([]byte{0, 0xff}, 100_000)).MarshalTo(nil),
		big.MarshalTo(nil),
	)
	encs = append(encs, encs...)
	stream := bytes.Join(encs, nil)
	want := decoded(encs)

	sources := []struct {
		name string
		wrap func(io.Reader) io.Reader
	}{
		{"whole", func(r io.Reader) io.Reader { return r }},
		{"half", iotest.HalfReader},
		{"data_err", iotest.DataErrReader},
		{"chunks_7", func(r io.Reader) io.Reader { return &chunkReader{r: r, n: 7} }},
	}
	for _, src := range sources {
		t.Run(src.name, func(t *testing.T) {
			got := readAll(t, NewReader(src.wrap(bytes.NewReader(stream))))
			assert.Equal(t, want, got)
		})
	}
}

func TestReader_ReadSizes(t *testing.T) {
	// Sweeping the read size puts a read boundary at every offset, on both the
	// in-place parse and the resumed scan.
	encs := sampleEncodings(t)
	stream := bytes.Join(encs, nil)
	want := decoded(encs)
	escaped := []byte{byte(TypeString), 'a', 0, 0xff, 'b', 0, byte(TypeString), 'c', 0}
	for n := 1; n <= 64; n++ {
		got := readAll(t, NewReader(&chunkReader{r: bytes.NewReader(stream), n: n}))
		require.Equal(t, want, got, "read size %d", n)

		r := NewReader(&chunkReader{r: bytes.NewReader(escaped), n: n})
		p := &Parser{}
		v, err := r.Read(p)
		require.NoError(t, err)
		require.Equal(t, "a\x00b", v.GetString(), "read size %d", n)
		v, err = r.Read(p)
		require.NoError(t, err)
		require.Equal(t, "c", v.GetString(), "read size %d", n)
		_, err = r.Read(p)
		require.Equal(t, io.EOF, err, "read size %d", n)
	}
}

func TestReader_Empty(t *testing.T) {
