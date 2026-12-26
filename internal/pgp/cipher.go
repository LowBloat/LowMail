package pgp

//lint:file-ignore SA1019 the old ciphers are only for reading old mail and keys

import (
	"crypto/aes"
	"crypto/des"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"

	"golang.org/x/crypto/blowfish"
	"golang.org/x/crypto/cast5"
	"golang.org/x/crypto/twofish"
)

// blockCipher is the one direction of a block cipher that CFB mode uses, also
// to decrypt.
type blockCipher interface {
	BlockSize() int
	Encrypt(dst, src []byte)
}

// cipherKeySizes in bytes, by the id of the cipher.
var cipherKeySizes = map[uint8]int{1: 16, 2: 24, 3: 16, 4: 16, 7: 16, 8: 24, 9: 32, 10: 32, 11: 16, 12: 24, 13: 32}

// newCipher makes a cipher by its OpenPGP id (RFC 9580 section 9.3). go-crypto
// has the AES ones, 3DES and CAST5; the others are only for reading mail of
// the time when they were in use.
func newCipher(id uint8, key []byte) (blockCipher, error) {
	size := cipherKeySizes[id]
	if size == 0 {
		return nil, fmt.Errorf("unknown cipher %d", id)
	}
	if len(key) != size {
		return nil, errors.New("the session key does not fit its cipher")
	}
	switch id {
	case 1:
		return newIDEA(key), nil
	case 2:
		return des.NewTripleDESCipher(key)
	case 3:
		return cast5.NewCipher(key)
	case 4:
		return blowfish.NewCipher(key)
	case 10:
		return twofish.NewCipher(key)
	case 11, 12, 13:
		return newCamellia(key), nil
	}
	return aes.NewCipher(key)
}

// decryptCFB decrypts data in plain CFB mode.
func decryptCFB(c blockCipher, iv, data []byte) []byte {
	size := c.BlockSize()
	out := make([]byte, len(data))
	previous, stream := iv, make([]byte, size)
	for i := 0; i < len(data); i += size {
		c.Encrypt(stream, previous)
		subtle.XORBytes(out[i:], data[i:], stream)
		previous = data[i:min(i+size, len(data))]
	}
	return out
}

// errMDC has the words LowMail always had for a message that was changed.
var errMDC = errors.New("IO error: Modification Detection Code error")

// openMDC decrypts an integrity protected data packet of version 1, the most
// common one. Nothing of a message whose hash does not match is given back
// (EFAIL), nor is the reason: a sender could learn from either.
func openMDC(cipher uint8, key, data []byte) ([]byte, error) {
	c, err := newCipher(cipher, key)
	if err != nil {
		return nil, err
	}
	const trailer = 2 + sha1.Size
	prefix := c.BlockSize() + 2
	if len(data) < prefix+trailer {
		return nil, errMDC
	}
	// OpenPGP's own variant of the mode is not used here (RFC 9580 section
	// 5.13.1): the vector is zero, and a random block begins the text.
	plain := decryptCFB(c, make([]byte, c.BlockSize()), data)
	end := len(plain) - trailer
	sum := sha1.Sum(plain[:end+2])
	if subtle.ConstantTimeCompare(sum[:], plain[end+2:]) != 1 || plain[end] != 0xD3 || plain[end+1] != sha1.Size {
		return nil, errMDC
	}
	return plain[prefix:end], nil
}

// idea is the cipher of PGP 2.
type idea struct{ keys [52]uint16 }

func newIDEA(key []byte) *idea {
	hi, lo := binary.BigEndian.Uint64(key), binary.BigEndian.Uint64(key[8:])
	c := new(idea)
	for i := range c.keys {
		if i > 0 && i%8 == 0 {
			hi, lo = hi<<25|lo>>39, lo<<25|hi>>39
		}
		half := hi
		if i%8 >= 4 {
			half = lo
		}
		c.keys[i] = uint16(half >> (48 - 16*(i%4)))
	}
	return c
}

func (c *idea) BlockSize() int { return 8 }

// ideaMultiply multiplies modulo 65537, where 0 stands for 65536.
func ideaMultiply(a, b uint16) uint16 {
	if a == 0 {
		return 1 - b
	}
	if b == 0 {
		return 1 - a
	}
	p := uint32(a) * uint32(b)
	hi, lo := uint16(p>>16), uint16(p)
	if lo < hi {
		return lo - hi + 1
	}
	return lo - hi
}

func (c *idea) Encrypt(dst, src []byte) {
	x1, x2 := binary.BigEndian.Uint16(src), binary.BigEndian.Uint16(src[2:])
	x3, x4 := binary.BigEndian.Uint16(src[4:]), binary.BigEndian.Uint16(src[6:])
	for k := c.keys[:]; len(k) > 4; k = k[6:] {
		x1, x2, x3, x4 = ideaMultiply(x1, k[0]), x2+k[1], x3+k[2], ideaMultiply(x4, k[3])
		t := ideaMultiply(x1^x3, k[4])
		u := ideaMultiply(t+(x2^x4), k[5])
		t += u
		x1, x2, x3, x4 = x1^u, x3^u, x2^t, x4^t
	}
	k := c.keys[48:]
	binary.BigEndian.PutUint16(dst, ideaMultiply(x1, k[0]))
	binary.BigEndian.PutUint16(dst[2:], x3+k[1])
	binary.BigEndian.PutUint16(dst[4:], x2+k[2])
	binary.BigEndian.PutUint16(dst[6:], ideaMultiply(x4, k[3]))
}

// camellia is the cipher of RFC 3713.
type camellia struct {
	// white has the keys mixed in before and after, middle those of the
	// layers between each six rounds.
	white  [4]uint64
	rounds []uint64
	middle []uint64
}

func newCamellia(key []byte) *camellia {
	type block struct{ hi, lo uint64 }
	left := block{binary.BigEndian.Uint64(key), binary.BigEndian.Uint64(key[8:])}
	var right block
	switch len(key) {
	case 24:
		right.hi = binary.BigEndian.Uint64(key[16:])
		right.lo = ^right.hi
	case 32:
		right = block{binary.BigEndian.Uint64(key[16:]), binary.BigEndian.Uint64(key[24:])}
	}
	d1, d2 := left.hi^right.hi, left.lo^right.lo
	d2 ^= camelliaF(d1, 0xA09E667F3BCC908B)
	d1 ^= camelliaF(d2, 0xB67AE8584CAA73B2)
	d1, d2 = d1^left.hi, d2^left.lo
	d2 ^= camelliaF(d1, 0xC6EF372FE94F82BE)
	d1 ^= camelliaF(d2, 0x54FF53A5F1D36F1C)
	a := block{d1, d2}
	d1, d2 = a.hi^right.hi, a.lo^right.lo
	d2 ^= camelliaF(d1, 0x10E527FADE682D1D)
	d1 ^= camelliaF(d2, 0xB05688C2B3E6C1FD)
	b := block{d1, d2}

	pair := func(k block, turn uint) []uint64 {
		if turn >= 64 {
			k.hi, k.lo, turn = k.lo, k.hi, turn-64
		}
		return []uint64{k.hi<<turn | k.lo>>(64-turn), k.lo<<turn | k.hi>>(64-turn)}
	}
	join := func(pairs ...[]uint64) (all []uint64) {
		for _, p := range pairs {
			all = append(all, p...)
		}
		return all
	}
	c := new(camellia)
	if len(key) == 16 {
		copy(c.white[:], join(pair(left, 0), pair(a, 111)))
		c.rounds = join(
			pair(a, 0), pair(left, 15), pair(a, 15),
			pair(left, 45), pair(a, 45)[:1], pair(left, 60)[1:], pair(a, 60),
			pair(left, 94), pair(a, 94), pair(left, 111),
		)
		c.middle = join(pair(a, 30), pair(left, 77))
		return c
	}
	copy(c.white[:], join(pair(left, 0), pair(b, 111)))
	c.rounds = join(
		pair(b, 0), pair(right, 15), pair(a, 15),
		pair(b, 30), pair(left, 45), pair(a, 45),
		pair(right, 60), pair(b, 60), pair(left, 77),
		pair(right, 94), pair(a, 94), pair(left, 111),
	)
	c.middle = join(pair(right, 30), pair(left, 60), pair(a, 77))
	return c
}

func (c *camellia) BlockSize() int { return 16 }

func (c *camellia) Encrypt(dst, src []byte) {
	d1 := binary.BigEndian.Uint64(src) ^ c.white[0]
	d2 := binary.BigEndian.Uint64(src[8:]) ^ c.white[1]
	for i := 0; i < len(c.rounds); i += 2 {
		if i > 0 && i%6 == 0 {
			m := c.middle[i/3-2:]
			hi, lo := uint32(d1>>32), uint32(d1)
			lo ^= bits.RotateLeft32(hi&uint32(m[0]>>32), 1)
			hi ^= lo | uint32(m[0])
			d1 = uint64(hi)<<32 | uint64(lo)
			hi, lo = uint32(d2>>32), uint32(d2)
			hi ^= lo | uint32(m[1])
			lo ^= bits.RotateLeft32(hi&uint32(m[1]>>32), 1)
			d2 = uint64(hi)<<32 | uint64(lo)
		}
		d2 ^= camelliaF(d1, c.rounds[i])
		d1 ^= camelliaF(d2, c.rounds[i+1])
	}
	binary.BigEndian.PutUint64(dst, d2^c.white[2])
	binary.BigEndian.PutUint64(dst[8:], d1^c.white[3])
}

func camelliaF(in, key uint64) uint64 {
	x := in ^ key
	s := func(shift int) byte { return camelliaS[byte(x>>shift)] }
	turn := bits.RotateLeft8
	t1, t2, t3, t4 := s(56), turn(s(48), 1), turn(s(40), 7), camelliaS[turn(byte(x>>32), 1)]
	t5, t6, t7, t8 := turn(s(24), 1), turn(s(16), 7), camelliaS[turn(byte(x>>8), 1)], s(0)
	return binary.BigEndian.Uint64([]byte{
		t1 ^ t3 ^ t4 ^ t6 ^ t7 ^ t8,
		t1 ^ t2 ^ t4 ^ t5 ^ t7 ^ t8,
		t1 ^ t2 ^ t3 ^ t5 ^ t6 ^ t8,
		t2 ^ t3 ^ t4 ^ t5 ^ t6 ^ t7,
		t1 ^ t2 ^ t6 ^ t7 ^ t8,
		t2 ^ t3 ^ t5 ^ t7 ^ t8,
		t3 ^ t4 ^ t5 ^ t6 ^ t8,
		t1 ^ t4 ^ t5 ^ t6 ^ t7,
	})
}

// camelliaS is SBOX1; the other three are rotations of it.
var camelliaS = [256]byte{
	112, 130, 44, 236, 179, 39, 192, 229, 228, 133, 87, 53, 234, 12, 174, 65,
	35, 239, 107, 147, 69, 25, 165, 33, 237, 14, 79, 78, 29, 101, 146, 189,
	134, 184, 175, 143, 124, 235, 31, 206, 62, 48, 220, 95, 94, 197, 11, 26,
	166, 225, 57, 202, 213, 71, 93, 61, 217, 1, 90, 214, 81, 86, 108, 77,
	139, 13, 154, 102, 251, 204, 176, 45, 116, 18, 43, 32, 240, 177, 132, 153,
	223, 76, 203, 194, 52, 126, 118, 5, 109, 183, 169, 49, 209, 23, 4, 215,
	20, 88, 58, 97, 222, 27, 17, 28, 50, 15, 156, 22, 83, 24, 242, 34,
	254, 68, 207, 178, 195, 181, 122, 145, 36, 8, 232, 168, 96, 252, 105, 80,
	170, 208, 160, 125, 161, 137, 98, 151, 84, 91, 30, 149, 224, 255, 100, 210,
	16, 196, 0, 72, 163, 247, 117, 219, 138, 3, 230, 218, 9, 63, 221, 148,
	135, 92, 131, 2, 205, 74, 144, 51, 115, 103, 246, 243, 157, 127, 191, 226,
	82, 155, 216, 38, 200, 55, 198, 59, 129, 150, 111, 75, 19, 190, 99, 46,
	233, 121, 167, 140, 159, 110, 188, 142, 41, 245, 249, 182, 47, 253, 180, 89,
	120, 152, 6, 106, 231, 70, 113, 186, 212, 37, 171, 66, 136, 162, 141, 250,
	114, 7, 185, 85, 248, 238, 172, 10, 54, 73, 42, 104, 60, 56, 241, 164,
	64, 40, 211, 123, 187, 201, 67, 193, 21, 227, 173, 244, 119, 199, 128, 158,
}
