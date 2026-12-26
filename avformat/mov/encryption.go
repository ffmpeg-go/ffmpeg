// Encryption of MP4 files
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/mov.c, libavutil/aes_ctr.c and libavutil/encryption_info.c in FFmpeg 9.1.

package mov

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// keySize is the number of bytes in a key, in the name of a key, and in a block of the cipher.
const keySize = aes.BlockSize

// keyOptions contains the keys that the user gives.
type keyOptions struct {
	key   []byte            // The key for all samples whose key is not in the list. It is nil if the user does not give it.
	named map[string]string // The hexadecimal keys. The index is the hexadecimal name of the key.

	audibleActivation, audibleFixed []byte
	audibleKey, audibleVector       []byte
}

// readKeyOptions reads the options with keys.
//
// Parameters:
//   - o: the options.
func readKeyOptions(o *avutil.Options) keyOptions {
	binaryOption := func(name string) []byte { return avutil.Option(o, name, nil, hex.DecodeString) }
	k := keyOptions{
		key:               binaryOption("decryption_key"),
		named:             avutil.Option(o, "decryption_keys", nil, parseKeys),
		audibleActivation: binaryOption("activation_bytes"),
		audibleFixed:      binaryOption("audible_fixed_key"),
		audibleKey:        binaryOption("audible_key"),
		audibleVector:     binaryOption("audible_iv"),
	}
	if k.audibleFixed == nil {
		k.audibleFixed, _ = hex.DecodeString("77214d4b196a87cd520045fd20a51d67")
	}
	return k
}

// parseKeys reads a list of keys with the format "name=key:name=key".
//
// Parameters:
//   - text: the list.
func parseKeys(text string) (map[string]string, error) {
	keys := make(map[string]string)
	for item := range strings.SplitSeq(text, ":") {
		name, key, correct := strings.Cut(item, "=")
		if !correct {
			return nil, fmt.Errorf("mov: %q does not have the format name=key", item)
		}
		keys[strings.ToLower(name)] = key
	}
	return keys, nil
}

// exist tells if the user gives a key for MP4 encryption.
func (k *keyOptions) exist() bool { return k.key != nil || k.named != nil }

// find returns the key with a name.
//
// Parameters:
//   - name: the name of the key.
func (k *keyOptions) find(name []byte) ([]byte, error) {
	if text, found := k.named[hex.EncodeToString(name)]; found {
		key, err := hex.DecodeString(text)
		if err != nil || len(key) != keySize {
			return nil, damaged("the key for %x is not correct", name)
		}
		return key, nil
	}
	if k.key == nil {
		return nil, damaged("unable to find KID %x", name)
	}
	if len(k.key) != keySize {
		return nil, damaged("the default key has %d bytes and not %d", len(k.key), keySize)
	}
	return k.key, nil
}

// subsample is a part of a sample. It starts with bytes that are not encrypted.
type subsample struct{ clear, protected uint32 }

// encryption tells how a sample is encrypted.
type encryption struct {
	scheme     string // One of "cenc", "cens", "cbc1" and "cbcs".
	key        [keySize]byte
	vector     [keySize]byte
	encrypted  int // The number of encrypted blocks that follow each other. The two fields are zero if all blocks are.
	clear      int // The number of blocks after them that are not encrypted.
	subsamples []subsample
}

// sideData returns the contents of the side data for the encryption of a packet.
func (e *encryption) sideData() []byte {
	data := []byte(e.scheme)
	for _, v := range []int{e.encrypted, e.clear, keySize, keySize, len(e.subsamples)} {
		data = binary.BigEndian.AppendUint32(data, uint32(v))
	}
	data = append(append(data, e.key[:]...), e.vector[:]...)
	for _, s := range e.subsamples {
		data = binary.BigEndian.AppendUint32(data, s.clear)
		data = binary.BigEndian.AppendUint32(data, s.protected)
	}
	return data
}

// encryptionIndex tells how the samples of a track or of a fragment are encrypted.
type encryptionIndex struct {
	samples []*encryption // An element is nil if the sample uses the usual values of the track.

	// The file can also have this information in a different place. Then two atoms give the positions and the sizes.
	count   int // The number of samples.
	size    int // The size of the information about each sample. It is zero if the sizes are different.
	sizes   []byte
	offsets []int64
}

// protection is the encryption of a track.
type protection struct {
	usual      *encryption // It is nil if the track is not encrypted.
	index      *encryptionIndex
	vectorSize int // The number of bytes of the initialization vector in the information about each sample.
	block      cipher.Block
}

// readOriginalFormat reads the codec of a track, which is encrypted or which has more information in a "wave" atom.
func (d *demuxer) readOriginalFormat(atom) error {
	format := d.r.Tag()
	t := d.described()
	if t == nil {
		return nil
	}
	s := t.stream
	switch t.format {
	case "encv", "enca":
		if id := setFormat(s, format); s.ID == avcodec.None || s.ID == id {
			s.ID, t.format = id, format
		} else {
			d.warn("ignoring 'frma' atom of '%s', stream has codec %s", kindName(format), s.ID)
		}
	case format:
	default:
		d.warn("ignoring 'frma' atom of '%s', stream format is '%s'", kindName(format), kindName(t.format))
	}
	return nil
}

// protected returns the last track for an atom about its encryption. It is nil if there is no track.
func (d *demuxer) protected() (*track, error) {
	t := d.last()
	if t == nil {
		return nil, nil
	}
	if t.onlyFormat != 0 {
		return nil, damaged("only the first sample description can be encrypted")
	}
	return t, nil
}

// setUsual returns the usual values for the encryption of a track. It adds them if they do not exist.
func (p *protection) setUsual() *encryption {
	if p.usual == nil {
		p.usual = &encryption{scheme: noFormat}
	}
	return p.usual
}

// readScheme reads the type of the encryption.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readScheme(a atom) error {
	t, err := d.protected()
	if t == nil {
		return err
	}
	if a.size < 8 {
		return damaged("the schm atom is too short")
	}
	d.r.Skip(4)
	t.protection.setUsual().scheme = d.r.Tag()
	return nil
}

// readTrackEncryption reads the usual values for the encryption of the samples.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readTrackEncryption(a atom) error {
	t, err := d.protected()
	if t == nil {
		return err
	}
	r, p := d.r, &t.protection
	usual := p.setUsual()
	if a.size < 20 {
		return damaged("the tenc atom is too short")
	}
	version, _ := d.readVersion()
	r.Skip(1)
	pattern := r.Byte()
	if version > 0 {
		usual.encrypted, usual.clear = int(pattern>>4), int(pattern&15)
	}
	encrypted := r.Byte() != 0
	if encrypted && p.index == nil {
		p.index = new(encryptionIndex)
	}
	p.vectorSize = int(r.Byte())
	if p.vectorSize != 0 && p.vectorSize != 8 && p.vectorSize != keySize {
		return damaged("the size %d of the initialization vectors is not correct", p.vectorSize)
	}
	if r.Read(usual.key[:]); r.EOF() {
		return damaged("the name of the key is not complete")
	}
	if encrypted && p.vectorSize == 0 {
		size := int(r.Byte())
		if size != 8 && size != keySize {
			return damaged("the size %d of the initialization vector is not correct", size)
		}
		if r.Read(usual.vector[:size]); r.EOF() {
			return damaged("the initialization vector is not complete")
		}
	}
	return nil
}

// encryptionAt returns the place for the information about the samples that the file describes at present. This is the fragment,
// or the track if the program does not read a fragment. The result is nil if the track is not encrypted.
func (d *demuxer) encryptionAt() (*track, *encryptionIndex) {
	if info := d.fragments.present(); info != nil {
		t := d.withID(info.id)
		if t == nil {
			return nil, nil
		}
		if info.encryption == nil && t.protection.usual != nil {
			info.encryption = new(encryptionIndex)
		}
		return t, info.encryption
	}
	t := d.last()
	if t == nil {
		return nil, nil
	}
	p := &t.protection
	if p.index == nil && p.usual != nil {
		p.index = new(encryptionIndex)
	}
	return t, p.index
}

// readEncryption reads the information about the encryption of one sample.
//
// Parameters:
//   - p: the encryption of the track.
//   - divided: the information contains a list of the encrypted parts.
//
// The result is nil if the sample uses the usual values.
func (d *demuxer) readEncryption(p *protection, divided bool) (*encryption, error) {
	if p.usual == nil {
		return nil, damaged("the schm atom or the tenc atom is missing")
	}
	if p.vectorSize == 0 && !divided {
		return nil, nil
	}
	e, r := *p.usual, d.r
	r.Read(e.vector[:p.vectorSize])
	if divided {
		const width = 6
		count := int(r.Big16())
		e.subsamples = make([]subsample, 0, count)
		d.entries(count, width, func(entry []byte) {
			e.subsamples = append(e.subsamples,
				subsample{uint32(binary.BigEndian.Uint16(entry)), binary.BigEndian.Uint32(entry[2:])})
		})
	}
	if r.EOF() {
		return nil, damaged("the information about the encryption is not complete")
	}
	return &e, nil
}

// readSampleEncryption reads the information about the encryption of the samples of a fragment or a track.
func (d *demuxer) readSampleEncryption(atom) error {
	t, index := d.encryptionAt()
	if index == nil || len(index.samples) != 0 {
		return nil
	}
	_, flags := d.readVersion()
	count := d.r.Big32()
	divided := flags&2 != 0
	if count > 1<<28 || count > largestRun && t.protection.vectorSize == 0 && !divided {
		return damaged("the number %d of encrypted samples is not correct", count)
	}
	var samples []*encryption
	for range count {
		e, err := d.readEncryption(&t.protection, divided)
		if err != nil {
			return err
		}
		if d.r.EOF() {
			return damaged("the senc atom is not complete")
		}
		samples = append(samples, e)
	}
	index.samples = samples
	return nil
}

// startAuxiliary reads the start of an atom that tells where the information about the samples is.
//
// The result is false if the program must ignore the atom.
func (d *demuxer) startAuxiliary() (t *track, index *encryptionIndex, version byte, use bool, err error) {
	t, index = d.encryptionAt()
	if index == nil || len(index.samples) != 0 {
		return t, index, 0, false, nil
	}
	version, flags := d.readVersion()
	usual := t.protection.usual
	if flags&1 == 0 {
		return t, index, version, usual != nil, nil
	}
	kind, parameter := d.r.Tag(), d.r.Big32()
	if usual != nil {
		return t, index, version, kind == usual.scheme && parameter == 0, nil
	}
	if parameter == 0 && slices.Contains([]string{"cenc", "cens", "cbc1", "cbcs"}, kind) {
		err = damaged("the schm atom or the tenc atom is missing")
	}
	return t, index, version, false, err
}

// readAuxiliarySizes reads the sizes of the information about the samples.
func (d *demuxer) readAuxiliarySizes(atom) error {
	t, index, _, use, err := d.startAuxiliary()
	if index != nil && index.count != 0 && len(index.samples) == 0 {
		return damaged("the track has two saiz atoms")
	}
	if !use {
		return err
	}
	index.size = int(d.r.Byte())
	count := d.r.Big32()
	if index.size == 0 {
		if count == 0 {
			return damaged("the saiz atom is empty")
		}
		if index.sizes, err = d.bytes(int64(count)); err != nil {
			return err
		}
	}
	index.count = int(count)
	return d.readAuxiliary(t, index)
}

// readAuxiliaryOffsets reads the positions of the information about the samples.
func (d *demuxer) readAuxiliaryOffsets(atom) error {
	t, index, version, use, err := d.startAuxiliary()
	if index != nil && len(index.offsets) != 0 && len(index.samples) == 0 {
		return damaged("the track has two saio atoms")
	}
	if !use {
		return err
	}
	base, count := int64(0), d.r.Big32()
	if d.fragments.current >= 0 {
		base = d.fragment.base
	}
	var offsets []int64
	for range count {
		var offset int64
		if version == 0 {
			offset = int64(d.r.Big32())
		} else {
			offset = int64(d.r.Big64())
		}
		if d.r.EOF() {
			return damaged("the saio atom is not complete")
		}
		offsets = append(offsets, base+offset)
	}
	index.offsets = offsets
	return d.readAuxiliary(t, index)
}

// readAuxiliary reads the information about the samples if the program knows its position and its size.
//
// Parameters:
//   - t: the track.
//   - index: the place for the information.
func (d *demuxer) readAuxiliary(t *track, index *encryptionIndex) error {
	if index.count == 0 || len(index.offsets) == 0 {
		return nil
	}
	if len(index.offsets) != 1 {
		return damaged("only one part with information about the encryption is supported")
	}
	r, p := d.r, &t.protection
	start := r.Tell()
	if !r.Seekable() || r.SeekTo(index.offsets[0]) != nil {
		return nil // A different atom can also contain the information.
	}
	defer r.SeekTo(start)
	var samples []*encryption
	for i := range index.count {
		size := index.size
		if size == 0 {
			size = int(index.sizes[i])
		}
		e, err := d.readEncryption(p, size > p.vectorSize)
		if err != nil {
			return err
		}
		if r.EOF() {
			return damaged("the information about the encryption is not complete")
		}
		samples = append(samples, e)
	}
	index.samples = samples
	return nil
}

// readProtectionHeader reads the data that a system for digital rights needs. The program appends it to the side data.
func (d *demuxer) readProtectionHeader(atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	version, _ := d.readVersion()
	system, err := d.bytes(keySize)
	if err != nil {
		return err
	}
	var count uint32
	var names []byte
	if version > 0 {
		count = d.r.Big32()
		if names, err = d.bytes(int64(count) * keySize); err != nil {
			return err
		}
	}
	contents, err := d.bytes(int64(d.r.Big32()))
	if err != nil {
		return err
	}
	if d.r.EOF() {
		return damaged("the pssh atom is not complete")
	}

	order := binary.BigEndian
	data := slices.Clone(t.stream.SideData.Get(avcodec.SideEncryptionInit))
	if data == nil {
		data = make([]byte, 4)
	}
	order.PutUint32(data, order.Uint32(data)+1)
	for _, v := range []uint32{keySize, count, keySize, uint32(len(contents))} {
		data = order.AppendUint32(data, v)
	}
	data = append(append(append(data, system...), names...), contents...)
	t.stream.SideData.Set(avcodec.SideEncryptionInit, data)
	return nil
}

// decrypt decrypts a packet if the user gives a key. If not, it adds the information about the encryption to the packet.
//
// Parameters:
//   - t: the track.
//   - p: the packet.
//   - sample: the number of the sample in the tables of the file.
func (d *demuxer) decrypt(t *track, p *avcodec.Packet, sample int) error {
	index, number := t.protection.index, sample
	if len(d.fragments.items) != 0 {
		items := d.fragments.items
		i := d.fragments.find(p.Position)
		if i == len(items) || items[i].position > p.Position {
			i--
		}
		if i >= 0 {
			if info := items[i].track(t.id); info != nil {
				switch {
				case info.description != 1: // The information is only about the first sample description.
					return nil
				case info.encryption != nil:
					index, number = info.encryption, sample-info.base
				}
			}
		}
	}
	if index == nil {
		return nil
	}
	if len(index.samples) == 0 && (index.count != 0 || len(index.offsets) != 0) {
		return damaged("only one of the atoms saiz and saio exists")
	}
	e := t.protection.usual
	if len(index.samples) != 0 {
		if number < 0 || number >= len(index.samples) {
			e = nil
		} else if index.samples[number] != nil {
			e = index.samples[number]
		}
	}
	if e == nil {
		return damaged("the number of samples in the information about the encryption is not correct")
	}
	keys := &d.options.keys
	if !keys.exist() {
		p.SideData.Set(avcodec.SideEncryption, e.sideData())
		return nil
	}
	if t.protection.block == nil {
		key, err := keys.find(e.key[:])
		if err != nil {
			return err
		}
		if t.protection.block, err = aes.NewCipher(key); err != nil {
			return err
		}
	}
	return e.decrypt(t.protection.block, p.Data)
}

// decrypt decrypts a sample.
//
// Parameters:
//   - block: the cipher with the key.
//   - data: the sample.
func (e *encryption) decrypt(block cipher.Block, data []byte) error {
	// start returns a function that decrypts the next bytes. It starts with the initialization vector.
	start, patterned := func() func([]byte) { return newCounter(block, e.vector) }, false
	switch e.scheme {
	case "cenc":
	case "cens":
		patterned = true
	case "cbc1", "cbcs":
		patterned = e.scheme == "cbcs"
		start = func() func([]byte) {
			mode := cipher.NewCBCDecrypter(block, e.vector[:])
			return func(b []byte) { mode.CryptBlocks(b, b[:len(b)&^(keySize-1)]) }
		}
	default:
		return damaged("the encryption '%s' is not known", kindName(e.scheme))
	}
	hasPattern := e.encrypted != 0 || e.clear != 0
	if !patterned && hasPattern || patterned && !hasPattern && len(e.subsamples) != 0 {
		return damaged("the pattern of the encrypted blocks does not agree with the encryption '%s'", e.scheme)
	}

	crypt := start()
	if len(e.subsamples) == 0 {
		crypt(data)
		return nil
	}
	for _, s := range e.subsamples {
		if uint64(s.clear)+uint64(s.protected) > uint64(len(data)) {
			return damaged("an encrypted part is larger than the sample")
		}
		part := data[s.clear:][:s.protected]
		data = data[s.clear+s.protected:]
		if !patterned {
			if e.scheme == "cbc1" && len(part)%keySize != 0 {
				return damaged("the size of an encrypted part is not a multiple of %d", keySize)
			}
			crypt(part)
			continue
		}
		if e.scheme == "cbcs" { // Each part starts with the initialization vector.
			crypt = start()
		}
		for encrypted := e.encrypted * keySize; len(part) >= encrypted && len(part) > 0; {
			crypt(part[:encrypted])
			part = part[encrypted:]
			part = part[min(e.clear*keySize, len(part)):]
		}
	}
	if len(data) != 0 {
		return damaged("a sample has %d bytes after its last encrypted part", len(data))
	}
	return nil
}

// newCounter returns a function that decrypts the next bytes in the counter mode. Only the last 8 bytes of the vector are the
// counter. When it becomes zero again, the first 8 bytes do not change. The standard library has a counter with 16 bytes.
//
// Parameters:
//   - block: the cipher with the key.
//   - vector: the start of the counter.
func newCounter(block cipher.Block, vector [keySize]byte) func([]byte) {
	stream := cipher.NewCTR(block, vector[:])
	blocks := -binary.BigEndian.Uint64(vector[8:]) // The number of blocks until the counter is zero.
	if blocks == 0 || blocks > 1<<58 {
		return func(b []byte) { stream.XORKeyStream(b, b) }
	}
	left := blocks * keySize
	return func(b []byte) {
		if uint64(len(b)) < left {
			stream.XORKeyStream(b, b)
			left -= uint64(len(b))
			return
		}
		stream.XORKeyStream(b[:left], b[:left])
		clear(vector[8:])
		stream = cipher.NewCTR(block, vector[:])
		stream.XORKeyStream(b[left:], b[left:])
		left = 1 << 62
	}
}
