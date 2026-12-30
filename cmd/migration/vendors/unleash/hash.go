package unleash

import (
	"encoding/binary"
	"math/bits"
)

const (
	rolloutSeed = 0
	variantSeed = 86028157
)

// murmur3 is MurmurHash3 x86 32 bits.
func murmur3(data string, seed uint32) uint32 {
	const c1, c2 = 0xcc9e2d51, 0x1b873593
	h, n := seed, uint32(len(data)) // #nosec G115 -- the algorithm uses the length modulo 2^32
	b := []byte(data)
	for ; len(b) >= 4; b = b[4:] {
		k := binary.LittleEndian.Uint32(b) * c1
		h ^= bits.RotateLeft32(k, 15) * c2
		h = bits.RotateLeft32(h, 13)*5 + 0xe6546b64
	}
	var k uint32
	for i, c := range b {
		k |= uint32(c) << (8 * i)
	}
	h ^= bits.RotateLeft32(k*c1, 15) * c2
	h ^= n
	h ^= h >> 16
	h *= 0x85ebca6b
	h ^= h >> 13
	h *= 0xc2b2ae35
	return h ^ h>>16
}

// normalized places an identifier between 1 and scale.
func normalized(groupID, id string, scale, seed uint32) uint32 {
	return murmur3(groupID+":"+id, seed)%scale + 1
}
