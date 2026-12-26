// Encryption of RTMP connections
// Copyright (c) 2012 Samuel Pitoiset
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

// Ported to Go from libavformat/rtmpcrypt.c and rtmpdh.c in FFmpeg 9.1.

package rtmp

import (
	"crypto/cipher"
	"crypto/rand"
	"crypto/rc4"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/big"

	"golang.org/x/crypto/blowfish"
	"golang.org/x/crypto/xtea"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// crypt is a connection of the protocol RTMPE. After the handshake, it encrypts all data. The method is old and is not
// secure, thus use the protocol rtmps if the server supports it.
type crypt struct {
	avformat.Resource
	private     *big.Int
	public      []byte
	in, out     *rc4.Cipher
	isEncrypted bool // The handshake is complete.
	scratch     []byte
}

// openCrypt opens "ffrtmpcrypt://host:port".
//
// Parameters: refer to [avformat.Protocol].
func openCrypt(address string, a *avformat.Access) (avformat.Resource, error) {
	var tunnels bool
	if err := a.ReadOptions(address, func(o *avutil.Options) { tunnels = o.Bool("ffrtmpcrypt_tunneling", false) }); err != nil {
		return nil, err
	}
	target := avformat.SplitAddress(address)
	lower := avformat.Address{Scheme: "tcp", Host: target.Host, Port: target.Port}
	if tunnels {
		lower.Scheme = "ffrtmphttp"
	} else if lower.Port < 0 {
		lower.Port = defaultPort
	}
	next, err := a.With(avformat.ForReading|avformat.ForWriting, map[string]string{"listen": "0"}).Open(lower.String())
	if err != nil {
		return nil, err
	}
	return &crypt{Resource: next}, nil
}

// Read implements [avformat.Resource].
func (c *crypt) Read(p []byte) (int, error) {
	n, err := c.Resource.Read(p)
	if c.isEncrypted {
		c.in.XORKeyStream(p[:n], p[:n])
	}
	return n, err
}

// Write implements [avformat.Resource].
func (c *crypt) Write(p []byte) (int, error) {
	if !c.isEncrypted {
		return c.Resource.Write(p)
	}
	c.scratch = append(c.scratch[:0], p...)
	c.out.XORKeyStream(c.scratch, c.scratch)
	return c.Resource.Write(c.scratch)
}

// CloseWrite implements [halfCloser].
func (c *crypt) CloseWrite() error { return closeWrite(c.Resource) }

// keySize is the number of bytes in a public key.
const keySize = 128

// These are the numbers of the Diffie-Hellman method: the group with 1024 bits from RFC 2409. The order is half of the
// prime number.
var (
	prime, _ = new(big.Int).SetString("FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD1"+
		"29024E088A67CC74020BBEA63B139B22514A08798E3404DD"+
		"EF9519B3CD3A431B302B0A6DF25F14374FE1356D6D51C245"+
		"E485B576625E7EC6F44C42E9A637ED6B0BFF5CB6F406B7ED"+
		"EE386BFB5A899FA5AE9F24117C4B1FE649286651ECE65381"+
		"FFFFFFFFFFFFFFFF", 16)
	order     = new(big.Int).Rsh(prime, 1)
	generator = big.NewInt(2)
	one       = big.NewInt(1)
)

// isPublicKey tells if a number can be a public key. This also shows if the position of the key in the handshake is correct,
// because half of the numbers are not a key.
//
// Parameters:
//   - y: the number.
func isPublicKey(y *big.Int) bool {
	return y.Cmp(one) > 0 && y.Cmp(new(big.Int).Sub(prime, one)) < 0 && new(big.Int).Exp(y, order, prime).Cmp(one) == 0
}

// makeKeys makes a private and a public key.
func (c *crypt) makeKeys() error {
	bytes := make([]byte, keySize-1)
	for {
		if _, err := rand.Read(bytes); err != nil {
			return err
		}
		c.private = new(big.Int).SetBytes(bytes)
		if public := new(big.Int).Exp(generator, c.private, prime); isPublicKey(public) {
			c.public = public.FillBytes(make([]byte, keySize))
			return nil
		}
	}
}

// keyPlace returns the position of the public key in a handshake.
//
// Parameters:
//   - data: the handshake.
//   - scheme: plainScheme or encryptedScheme. It gives the position of the digest, and the key is in the other half.
func keyPlace(data []byte, scheme int) int {
	if scheme == plainScheme {
		return place(data, 1532, 632, 772)
	}
	return place(data, 768, 632, 8)
}

// agree calculates the keys of the two directions.
//
// Parameters:
//   - other: the public key of the other program.
func (c *crypt) agree(other []byte) error {
	y := new(big.Int).SetBytes(other)
	if !isPublicKey(y) {
		return errors.New("the RTMPE server gave an incorrect key")
	}
	secret := y.Exp(y, c.private, prime).FillBytes(make([]byte, keySize))
	c.out, _ = rc4.NewCipher(digest(secret, other)[:16]) // This size is always correct.
	c.in, _ = rc4.NewCipher(digest(secret, c.public)[:16])
	return nil
}

// start starts the encryption. The first bytes of the key stream belong to the handshake, but the programs do not use them.
func (c *crypt) start() {
	var skipped [handshakeSize]byte
	c.in.XORKeyStream(skipped[:], skipped[:])
	c.out.XORKeyStream(skipped[:], skipped[:])
	c.isEncrypted = true
}

// These are the types of encryption in the first byte of a handshake. The last two also encrypt the signatures.
const (
	versionPlain    = 3
	versionCrypt    = 6
	versionXTEA     = 8
	versionBlowfish = 9
)

// encryptSignature encrypts a signature in the handshake.
//
// Parameters:
//   - signature: the signature. The function changes it.
//   - key: the digest that selects the keys.
//   - version: the type of encryption.
func encryptSignature(signature, key []byte, version byte) {
	for i := 0; i < digestSize; i += 8 {
		var block cipher.Block
		number := key[i] % 15
		switch version { // The keys always have a correct size.
		case versionXTEA:
			words, _ := hex.DecodeString(xteaKeys[number])
			swapWords(words)
			block, _ = xtea.NewCipher(words)
		case versionBlowfish:
			text, _ := hex.DecodeString(blowfishKeys[number])
			block, _ = blowfish.NewCipher(text)
		default:
			return
		}
		part := signature[i:][:8]
		swapWords(part) // RTMPE uses little-endian words, but the packages use big-endian words.
		block.Encrypt(part, part)
		swapWords(part)
	}
}

// swapWords changes the byte order of 32-bit words.
//
// Parameters:
//   - data: the words.
func swapWords(data []byte) {
	for ; len(data) >= 4; data = data[4:] {
		binary.LittleEndian.PutUint32(data, binary.BigEndian.Uint32(data))
	}
}

// xteaKeys has the keys for the signatures of versionXTEA.
var xteaKeys = [16]string{
	"b234f0bf1f08d91195b7dfcc32e78d74",
	"b65e6a080e094317b85af06ee2395afe",
	"6f95107b2105ce763aa78823a1490144",
	"17f343a9b21bf1ebeea591a63963f317",
	"0ae0307a2ce229b5a5ae87a0ac79cbc0",
	"230ccebdffdeeb2f16aefa1c9d232311",
	"7b3fdd552ee6e77799c4b89be41e48c9",
	"b4b67b403691e87155bfaea739b833ca",
	"c3bdf6fc97363cb625f8e47cb259d904",
	"fd91e0284c4c954100dbb77ff866a0e3",
	"765b8457031b254fcd5bd446290dc3a2",
	"f8eecc0a46b555da523447033b716358",
	"dc7520b8ee1f5fa7e86842d8cc442aa7",
	"9e6ecf07257b6da16caea79f29562fd9",
	"e4eab1fee13c8c8ca764004e2a7c386a",
	"27943a89a21330cc5b3806f127f929a8",
}

// blowfishKeys has the keys for the signatures of versionBlowfish.
var blowfishKeys = [16]string{
	"7934774c67d1383adfb356be8b7bd02438e07358415d6967",
	"46f6b4cc0193e3a19e7d3c655586fd098ff7b3c46f41ca5c",
	"1ae7e2f3f9147994c0d39743087bb384432f9d843f21019b",
	"d3e354b0f71df62b5a434d0483643e0d592f61cbb16a590d",
	"c8c1e9b8165699217b5b36b7b59bdf06492c97f59548857e",
	"ebe5e62ea4bad42cf216e08f6623a94341ce381484950053",
	"66db90f03b4ff56fe49c2089355ed2b2c39e9f7f63b22881",
	"bb20aced2a046a1994989bc8ffcd93efc60d56a7eb13d930",
	"bcf2438209408a8725436de6bba4b944583f217c99bb3f24",
	"ec1aaacdcebd5311d2fb83b6c3baab4f6279e865a9922876",
	"c60c300391182d7b79dae1d564779a12c5b1d7914f964ca3",
	"d77c2abfa6e7857c45adff1294d8dea45c3d79a444025d22",
	"16190d816a4cc7f8b8f94ecd2c9e9084b2082560e11eae18",
	"e97c58261b519e49826061fca0a01bcdf505d6a66d0788a3",
	"2b97118bd94ed9df20e39c10e6a1352111f9130d0b2465b2",
	"536a4c54ac8b9bb89729fc602c5b3a8568b5aa6a44cd3fa7",
}
