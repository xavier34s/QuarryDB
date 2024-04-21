package simd

import (
	"math"
	"math/rand"
	"testing"
)

// naive references — trivially correct, used to validate the active kernels.
func refDot(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

func refL2sq(a, b []float32) float64 {
	var s float64
	for i := range a {
		d := float64(a[i]) - float64(b[i])
		s += d * d
	}
	return s
}

func randVec(r *rand.Rand, n int) []float32 {
	v := make([]float32, n)
	for i := range v {
		v[i] = r.Float32()*2 - 1
	}
	return v
}

// closeTo allows for float32 accumulation error, scaled by magnitude.
func closeTo(got, want float64) bool {
	tol := 1e-3 * (1 + math.Abs(want))
	return math.Abs(got-want) <= tol
}

func TestKernelsMatchReference(t *testing.T) {
	t.Logf("Accelerated()=%v", Accelerated())
	r := rand.New(rand.NewSource(1))
	// cover SIMD block boundaries, tails, odd and short lengths
	lengths := []int{1, 2, 3, 4, 5, 7, 8, 13, 15, 16, 17, 31, 32, 33, 63, 64, 96, 100, 127, 128, 256, 768, 1000}
	for _, n := range lengths {
		for trial := 0; trial < 8; trial++ {
			a, b := randVec(r, n), randVec(r, n)

			if got, want := float64(Dot(a, b)), refDot(a, b); !closeTo(got, want) {
				t.Errorf("Dot n=%d: got %v want %v", n, got, want)
			}
			if got, want := float64(L2Squared(a, b)), refL2sq(a, b); !closeTo(got, want) {
				t.Errorf("L2Squared n=%d: got %v want %v", n, got, want)
			}
			if got, want := float64(Distance(a, b)), math.Sqrt(refL2sq(a, b)); !closeTo(got, want) {
				t.Errorf("Distance n=%d: got %v want %v", n, got, want)
			}
			if got, want := float64(Norm(a)), math.Sqrt(refDot(a, a)); !closeTo(got, want) {
				t.Errorf("Norm n=%d: got %v want %v", n, got, want)
			}
			da, db := refDot(a, a), refDot(b, b)
			wantCos := refDot(a, b) / (math.Sqrt(da) * math.Sqrt(db))
			if got := float64(CosineSimilarity(a, b)); !closeTo(got, wantCos) {
				t.Errorf("CosineSimilarity n=%d: got %v want %v", n, got, wantCos)
			}
		}
