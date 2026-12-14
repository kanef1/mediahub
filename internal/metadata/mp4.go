package metadata

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	maxTagBytes   = 4096
	maxBoxDepth   = 10
	boxHeaderSize = 8
)

var (
	boxTypeMoov = [4]byte{'m', 'o', 'o', 'v'}
	boxTypeUdta = [4]byte{'u', 'd', 't', 'a'}
	boxTypeMeta = [4]byte{'m', 'e', 't', 'a'}
	boxTypeIlst = [4]byte{'i', 'l', 's', 't'}
	boxTypeNam  = [4]byte{0xA9, 'n', 'a', 'm'} // ©nam
	boxTypeData = [4]byte{'d', 'a', 't', 'a'}
)

type mp4BoxHeader struct {
	typ        [4]byte
	headerSize int64
	totalSize  int64
	payloadEnd int64
}

// ExtractMP4TitleFromFile открывает файл на диске и читает встроенный MP4-тег title (©nam).
// Если тег отсутствует или файл не является MP4, возвращает "", nil.
func ExtractMP4TitleFromFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() {
		_ = f.Close()
	}()
	return ExtractMP4Title(f)
}

// ExtractMP4Title ищет встроенный MP4/MOV тег title (moov -> udta -> meta -> ilst -> ©nam -> data).
// Крупные боксы вроде mdat пропускаются через Seek без чтения содержимого в память.
func ExtractMP4Title(r io.ReadSeeker) (string, error) {
	if r == nil {
		return "", nil
	}
	end, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return "", fmt.Errorf("seek mp4 end: %w", err)
	}
	if end < boxHeaderSize {
		return "", nil
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("seek mp4 start: %w", err)
	}

	return findTitleInRange(r, 0, end, 0)
}

func findTitleInRange(r io.ReadSeeker, start, limit int64, depth int) (string, error) {
	if depth > maxBoxDepth {
		return "", nil
	}

	pos := start
	for pos+boxHeaderSize <= limit {
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return "", fmt.Errorf("seek box at %d: %w", pos, err)
		}

		hdr, ok, err := readBoxHeader(r, pos, limit)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", nil
		}

		payloadStart := pos + hdr.headerSize
		switch hdr.typ {
		case boxTypeMoov, boxTypeUdta, boxTypeIlst:
			title, err := findTitleInRange(r, payloadStart, hdr.payloadEnd, depth+1)
			if err != nil {
				return "", err
			}
			if title != "" {
				return title, nil
			}
		case boxTypeMeta:
			// В ISO BMFF бокс meta имеет 4-байтовый заголовок FullBox (version + flags),
			// однако в некоторых старых QuickTime-файлах дочерние боксы идут сразу.
			childStart := detectMetaChildrenStart(r, payloadStart, hdr.payloadEnd)
			title, err := findTitleInRange(r, childStart, hdr.payloadEnd, depth+1)
			if err != nil {
				return "", err
			}
			if title != "" {
				return title, nil
			}
		case boxTypeNam:
			title, err := findDataValueInRange(r, payloadStart, hdr.payloadEnd)
			if err != nil {
				return "", err
			}
			if title != "" {
				return title, nil
			}
		}

		if hdr.payloadEnd <= pos {
			break
		}
		pos = hdr.payloadEnd
	}

	return "", nil
}

func findDataValueInRange(r io.ReadSeeker, start, limit int64) (string, error) {
	pos := start
	for pos+boxHeaderSize <= limit {
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return "", err
		}
		hdr, ok, err := readBoxHeader(r, pos, limit)
		if err != nil || !ok {
			return "", err
		}

		payloadStart := pos + hdr.headerSize
		if hdr.typ == boxTypeData {
			// В атоме data первые 8 байт: version/type (4) + locale (4), далее полезная строка.
			const dataHeaderBytes = 8
			valStart := payloadStart + dataHeaderBytes
			if valStart < hdr.payloadEnd {
				valLen := hdr.payloadEnd - valStart
				if valLen > maxTagBytes {
					valLen = maxTagBytes
				}
				if _, err := r.Seek(valStart, io.SeekStart); err != nil {
					return "", err
				}
				buf := make([]byte, valLen)
				if _, err := io.ReadFull(r, buf); err != nil {
					return "", err
				}
				text := strings.TrimSpace(strings.TrimRight(string(buf), "\x00"))
				if text != "" {
					return text, nil
				}
			}
		}

		if hdr.payloadEnd <= pos {
			break
		}
		pos = hdr.payloadEnd
	}
	return "", nil
}

func readBoxHeader(r io.Reader, pos, limit int64) (mp4BoxHeader, bool, error) {
	var buf [8]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return mp4BoxHeader{}, false, nil
		}
		return mp4BoxHeader{}, false, err
	}

	size32 := binary.BigEndian.Uint32(buf[0:4])
	var typ [4]byte
	copy(typ[:], buf[4:8])

	headerSize := int64(boxHeaderSize)
	var totalSize int64

	switch size32 {
	case 0:
		totalSize = limit - pos
	case 1:
		if pos+16 > limit {
			return mp4BoxHeader{}, false, nil
		}
		var extBuf [8]byte
		if _, err := io.ReadFull(r, extBuf[:]); err != nil {
			return mp4BoxHeader{}, false, nil
		}
		extSize := binary.BigEndian.Uint64(extBuf[:])
		if extSize < 16 || extSize > uint64(limit-pos) {
			return mp4BoxHeader{}, false, nil
		}
		headerSize = 16
		totalSize = int64(extSize)
	default:
		if uint64(size32) < boxHeaderSize {
			return mp4BoxHeader{}, false, nil
		}
		totalSize = int64(size32)
	}

	payloadEnd := pos + totalSize
	if payloadEnd > limit {
		payloadEnd = limit
	}

	return mp4BoxHeader{
		typ:        typ,
		headerSize: headerSize,
		totalSize:  totalSize,
		payloadEnd: payloadEnd,
	}, true, nil
}

func detectMetaChildrenStart(r io.ReadSeeker, payloadStart, payloadEnd int64) int64 {
	if payloadStart+12 > payloadEnd {
		return payloadStart
	}
	if _, err := r.Seek(payloadStart, io.SeekStart); err != nil {
		return payloadStart
	}
	var peek [12]byte
	if _, err := io.ReadFull(r, peek[:]); err != nil {
		return payloadStart
	}

	// Если первые 4 байта нулевые (version=0, flags=0), а в [8:12] читаемый ASCII-код бокса (hdlr/ilst), пропускаем FullBox.
	if peek[0] == 0 && peek[1] == 0 && peek[2] == 0 && peek[3] == 0 && isPrintableBoxType(peek[8:12]) {
		return payloadStart + 4
	}
	// Если уже в [4:8] валидный тип бокса (например hdlr или ilst), используем смещение без FullBox.
	if isPrintableBoxType(peek[4:8]) {
		return payloadStart
	}
	return payloadStart + 4
}

func isPrintableBoxType(b []byte) bool {
	if len(b) != 4 {
		return false
	}
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}
