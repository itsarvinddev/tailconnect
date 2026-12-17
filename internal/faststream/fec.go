package faststream

import (
	"errors"
	"sync"
	"sync/atomic"
)

// Pure-Go GF(2^8) Cauchy Reed-Solomon erasure coding (primitive polynomial 0x11d).
//
// Any subset of K out of K+P shards reconstructs all K original data shards in
// 0 ms of network wait (zero RTT NACK stall). Optimized with precomputed 256x256
// GF multiplication tables and unrolled slice-XOR loops.

var (
	gfExp [512]byte
	gfLog [256]byte
	gfMul [256][256]byte
	gfInv [256]byte
)

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = byte(x)
		gfLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11d
		}
	}
	for i := 255; i < 512; i++ {
		gfExp[i] = gfExp[i-255]
	}
	for a := 1; a < 256; a++ {
		gfInv[a] = gfExp[255-int(gfLog[a])]
		for b := 1; b < 256; b++ {
			gfMul[a][b] = gfExp[int(gfLog[a])+int(gfLog[b])]
		}
	}
}

// cauchyCoeff returns the (row, col) entry of a systematic Cauchy parity matrix
// over GF(2^8): 1 / (x_row XOR y_col), guaranteed invertible for any K-subset
// of K+P rows as long as K + P <= 255.
func cauchyCoeff(parityRow, dataCol, dataShards int) byte {
	return gfInv[byte(dataShards+parityRow)^byte(dataCol)]
}

// gfMulAddSlice computes dst[i] ^= gfMul[c][src[i]] for all i in [0, len(src)).
func gfMulAddSlice(dst, src []byte, c byte) {
	if c == 0 {
		return
	}
	if c == 1 {
		i := 0
		n := len(src)
		for ; i+8 <= n; i += 8 {
			dst[i] ^= src[i]
			dst[i+1] ^= src[i+1]
			dst[i+2] ^= src[i+2]
			dst[i+3] ^= src[i+3]
			dst[i+4] ^= src[i+4]
			dst[i+5] ^= src[i+5]
			dst[i+6] ^= src[i+6]
			dst[i+7] ^= src[i+7]
		}
		for ; i < n; i++ {
			dst[i] ^= src[i]
		}
		return
	}
	row := &gfMul[c]
	i := 0
	n := len(src)
	for ; i+8 <= n; i += 8 {
		dst[i] ^= row[src[i]]
		dst[i+1] ^= row[src[i+1]]
		dst[i+2] ^= row[src[i+2]]
		dst[i+3] ^= row[src[i+3]]
		dst[i+4] ^= row[src[i+4]]
		dst[i+5] ^= row[src[i+5]]
		dst[i+6] ^= row[src[i+6]]
		dst[i+7] ^= row[src[i+7]]
	}
	for ; i < n; i++ {
		dst[i] ^= row[src[i]]
	}
}

// EncodeParity computes parityShards equal-length parity shards from dataShards
// input shards. If a data shard is shorter than stride, trailing bytes are
// treated as zero (no allocation or copy needed).
func EncodeParity(data [][]byte, parity [][]byte, stride int) error {
	k := len(data)
	p := len(parity)
	if k == 0 || p == 0 {
		return nil
	}
	if k+p > 255 {
		return errors.New("faststream/fec: total shards exceed GF(2^8) limit (255)")
	}
	for r := 0; r < p; r++ {
		if len(parity[r]) < stride {
			return errors.New("faststream/fec: parity buffer smaller than stride")
		}
		clear(parity[r][:stride])
		for c := 0; c < k; c++ {
			coeff := cauchyCoeff(r, c, k)
			s := data[c]
			if len(s) > stride {
				s = s[:stride]
			}
			gfMulAddSlice(parity[r][:len(s)], s, coeff)
		}
	}
	return nil
}

// ReconstructData recovers any missing data shards in-place using whichever K
// shards (data and/or parity) arrived. shards has length K+P; present[i] is
// true when shards[i] holds valid received bytes (zero-padded to stride).
// Missing data shards (i < K && !present[i]) must either have preallocated
// backing slices of length >= stride or nil (allocated on demand).
func ReconstructData(shards [][]byte, present []bool, k, p, stride int) error {
	if k <= 0 || k+p > 255 || len(shards) < k+p || len(present) < k+p {
		return errors.New("faststream/fec: invalid reconstruct arguments")
	}
	missingData := 0
	for i := 0; i < k; i++ {
		if !present[i] {
			missingData++
		}
	}
	if missingData == 0 {
		return nil
	}

	// Pick the first K available rows (preferring original data shards for
	// minimal work).
	availIdx := make([]int, 0, k)
	for i := 0; i < k+p && len(availIdx) < k; i++ {
		if present[i] {
			availIdx = append(availIdx, i)
		}
	}
	if len(availIdx) < k {
		return errors.New("faststream/fec: insufficient shards to reconstruct")
	}

	// Build the K x K encoding submatrix M for the chosen K rows and invert it
	// via Gauss-Jordan elimination over GF(2^8).
	mat := make([]byte, k*k)
	inv := make([]byte, k*k)
	for row := 0; row < k; row++ {
		inv[row*k+row] = 1
		idx := availIdx[row]
		if idx < k {
			mat[row*k+idx] = 1
		} else {
			pr := idx - k
			for col := 0; col < k; col++ {
				mat[row*k+col] = cauchyCoeff(pr, col, k)
			}
		}
	}

	for col := 0; col < k; col++ {
		pivot := -1
		for r := col; r < k; r++ {
			if mat[r*k+col] != 0 {
				pivot = r
				break
			}
		}
		if pivot < 0 {
			return errors.New("faststream/fec: singular coding matrix")
		}
		if pivot != col {
			for j := 0; j < k; j++ {
				mat[col*k+j], mat[pivot*k+j] = mat[pivot*k+j], mat[col*k+j]
				inv[col*k+j], inv[pivot*k+j] = inv[pivot*k+j], inv[col*k+j]
			}
		}
		scale := gfInv[mat[col*k+col]]
		if scale != 1 {
			rowMul := &gfMul[scale]
			for j := 0; j < k; j++ {
				mat[col*k+j] = rowMul[mat[col*k+j]]
				inv[col*k+j] = rowMul[inv[col*k+j]]
			}
		}
		for r := 0; r < k; r++ {
			if r == col {
				continue
			}
			factor := mat[r*k+col]
			if factor == 0 {
				continue
			}
			fMul := &gfMul[factor]
			for j := 0; j < k; j++ {
				mat[r*k+j] ^= fMul[mat[col*k+j]]
				inv[r*k+j] ^= fMul[inv[col*k+j]]
			}
		}
	}

	// Only reconstruct the missing data rows — existing data shards stay untouched!
	for d := 0; d < k; d++ {
		if present[d] {
			continue
		}
		if len(shards[d]) < stride {
			shards[d] = make([]byte, stride)
		} else {
			clear(shards[d][:stride])
		}
		out := shards[d][:stride]
		for j := 0; j < k; j++ {
			coeff := inv[d*k+j]
			if coeff == 0 {
				continue
			}
			src := shards[availIdx[j]]
			if len(src) > stride {
				src = src[:stride]
			}
			gfMulAddSlice(out[:len(src)], src, coeff)
		}
		present[d] = true
	}
	return nil
}

// AdaptiveFEC dynamically chooses how many Reed-Solomon parity shards to attach
// to each video frame based on EWMA packet loss and whether the frame is an IDR
// keyframe (keyframes get slightly higher protection because losing one stalls
// all subsequent deltas).
type AdaptiveFEC struct {
	mu            sync.Mutex
	lossEWMA      float64
	minParity     int
	maxRatio      float64
	lastRatioBits atomic.Uint32
}

// NewAdaptiveFEC creates an adaptive FEC controller.
// minParity=1 guarantees single-packet loss recovery even on clean links;
// set minParity=0 for zero parity overhead on 0%-loss LANs.
func NewAdaptiveFEC(minParity int) *AdaptiveFEC {
	if minParity < 0 {
		minParity = 0
	}
	return &AdaptiveFEC{
		minParity: minParity,
		maxRatio:  0.30,
	}
}

// ObserveLoss updates the EWMA loss estimate (lossRatio in [0, 1]).
func (a *AdaptiveFEC) ObserveLoss(lossRatio float64) {
	if lossRatio < 0 {
		lossRatio = 0
	}
	if lossRatio > 1 {
		lossRatio = 1
	}
	a.mu.Lock()
	if lossRatio > a.lossEWMA {
		// Fast attack on new packet loss so recovery kicks in within 1 feedback interval.
		a.lossEWMA = 0.5*a.lossEWMA + 0.5*lossRatio
	} else {
		// Gradual decay once link stabilizes.
		a.lossEWMA = 0.85*a.lossEWMA + 0.15*lossRatio
	}
	ratio := a.lossEWMA * 2.5
	if ratio > a.maxRatio {
		ratio = a.maxRatio
	}
	a.lastRatioBits.Store(uint32(ratio * 1000))
	a.mu.Unlock()
}

// ParityForFrame returns the number of RS parity shards to emit for a frame
// with dataShards payloads.
func (a *AdaptiveFEC) ParityForFrame(dataShards int, keyFrame bool) int {
	if dataShards <= 0 {
		return 0
	}
	ratio := float64(a.lastRatioBits.Load()) / 1000.0
	if keyFrame && ratio < 0.10 {
		ratio = 0.10 // Protect keyframes against 10% burst loss by default.
	}
	p := int(float64(dataShards)*ratio + 0.999)
	if a.minParity > p && (keyFrame || dataShards >= 2) {
		p = a.minParity
	}
	if dataShards+p > MaxTotalShards {
		p = MaxTotalShards - dataShards
	}
	if p > MaxParityShards {
		p = MaxParityShards
	}
	if p < 0 {
		return 0
	}
	return p
}
