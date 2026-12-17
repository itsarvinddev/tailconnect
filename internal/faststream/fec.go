package faststream

import (
	"errors"
	"sync"
	"sync/atomic"
)

const (
	gf256PrimitivePoly = 0x11d
	gf256FieldSize     = 256
	gf256Order         = gf256FieldSize - 1

	fecDefaultMaxRatio    = 0.30
	fecLossAttackWeight   = 0.50
	fecLossDecayWeight    = 0.15
	fecParitySafetyFactor = 2.5
	fecKeyframeMinRatio   = 0.10
	fecRatioPermilleScale = 1000
)

var (
	gfExp [gf256FieldSize * 2]byte
	gfLog [gf256FieldSize]byte
	gfMul [gf256FieldSize][gf256FieldSize]byte
	gfInv [gf256FieldSize]byte
)

func init() {
	x := 1
	for i := 0; i < gf256Order; i++ {
		gfExp[i] = byte(x)
		gfLog[x] = byte(i)
		x <<= 1
		if x&gf256FieldSize != 0 {
			x ^= gf256PrimitivePoly
		}
	}
	for i := gf256Order; i < len(gfExp); i++ {
		gfExp[i] = gfExp[i-gf256Order]
	}
	for a := 1; a < gf256FieldSize; a++ {
		gfInv[a] = gfExp[gf256Order-int(gfLog[a])]
		for b := 1; b < gf256FieldSize; b++ {
			gfMul[a][b] = gfExp[int(gfLog[a])+int(gfLog[b])]
		}
	}
}

func cauchyCoeff(parityRow, dataCol, dataShards int) byte {
	return gfInv[byte(dataShards+parityRow)^byte(dataCol)]
}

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

func EncodeParity(data [][]byte, parity [][]byte, stride int) error {
	k := len(data)
	p := len(parity)
	if k == 0 || p == 0 {
		return nil
	}
	if k+p > gf256Order {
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

func ReconstructData(shards [][]byte, present []bool, k, p, stride int) error {
	if k <= 0 || k+p > gf256Order || len(shards) < k+p || len(present) < k+p {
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

	availIdx := make([]int, 0, k)
	for i := 0; i < k+p && len(availIdx) < k; i++ {
		if present[i] {
			availIdx = append(availIdx, i)
		}
	}
	if len(availIdx) < k {
		return errors.New("faststream/fec: insufficient shards to reconstruct")
	}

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

type AdaptiveFEC struct {
	mu            sync.Mutex
	lossEWMA      float64
	minParity     int
	maxRatio      float64
	lastRatioBits atomic.Uint32
}

func NewAdaptiveFEC(minParity int) *AdaptiveFEC {
	if minParity < 0 {
		minParity = 0
	}
	return &AdaptiveFEC{
		minParity: minParity,
		maxRatio:  fecDefaultMaxRatio,
	}
}

func (a *AdaptiveFEC) ObserveLoss(lossRatio float64) {
	if lossRatio < 0 {
		lossRatio = 0
	}
	if lossRatio > 1 {
		lossRatio = 1
	}
	a.mu.Lock()
	if lossRatio > a.lossEWMA {
		a.lossEWMA = (1-fecLossAttackWeight)*a.lossEWMA + fecLossAttackWeight*lossRatio
	} else {
		a.lossEWMA = (1-fecLossDecayWeight)*a.lossEWMA + fecLossDecayWeight*lossRatio
	}
	ratio := a.lossEWMA * fecParitySafetyFactor
	if ratio > a.maxRatio {
		ratio = a.maxRatio
	}
	a.lastRatioBits.Store(uint32(ratio * fecRatioPermilleScale))
	a.mu.Unlock()
}

func (a *AdaptiveFEC) ParityForFrame(dataShards int, keyFrame bool) int {
	if dataShards <= 0 {
		return 0
	}
	ratio := float64(a.lastRatioBits.Load()) / fecRatioPermilleScale
	if keyFrame && ratio < fecKeyframeMinRatio {
		ratio = fecKeyframeMinRatio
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
