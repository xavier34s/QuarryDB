package anyenc

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fastjson"
)

func genLargeTestDoc() string {
	var sb strings.Builder
	sb.WriteString(`{"id":"doc-12345","items":[`)
	for i := 0; i < 50; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, `{"idx":%d,"name":"item-%d","val":%d}`, i, i, i*17)
	}
	sb.WriteString(`],"meta":{"created":"2025-01-15","version":3}}`)
	return sb.String()
}

var compressedLargeDoc = genLargeTestDoc()

func TestMarshalCompressedRoundtrip(t *testing.T) {
	a := &Arena{}
	fa := &fastjson.Arena{}
	p := &Parser{}

	jv := fastjson.MustParse(compressedLargeDoc)
	val := a.NewFromFastJson(jv)

	// Verify it's above threshold
	require.True(t, val.IsSizeBigger(CompressMinSize), "test doc must exceed CompressMinSize")

	var dst, scratch []byte
	dst, scratch = val.MarshalCompressed(nil, scratch)
	require.NotEmpty(t, dst)
	_ = scratch

	// First byte should be TypeCompressedObjectS2
	assert.Equal(t, byte(TypeCompressedObjectS2), dst[0])

	// Parse it back
	decoded, err := p.Parse(dst)
	require.NoError(t, err)
	require.NotNil(t, decoded)

	got := decoded.FastJson(fa).String()
	assert.Equal(t, compressedLargeDoc, got)
}

func TestMarshalCompressedSmallFallback(t *testing.T) {
	a := &Arena{}
	p := &Parser{}
