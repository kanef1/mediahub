package metadata

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/kanef1/mediahub/internal/domain"
)

func buildMP4Box(typ string, payload []byte) []byte {
	buf := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(buf[0:4], uint32(len(buf)))
	copy(buf[4:8], typ)
	copy(buf[8:], payload)
	return buf
}

func buildTestMP4WithTitle(title string) []byte {
	// data box: 4 bytes type (1=UTF8) + 4 bytes locale + title bytes
	dataPayload := append(make([]byte, 8), []byte(title)...)
	dataPayload[3] = 1
	dataBox := buildMP4Box("data", dataPayload)

	namBox := buildMP4Box("\xa9nam", dataBox)
	ilstBox := buildMP4Box("ilst", namBox)

	// meta box has 4-byte FullBox version/flags before children
	metaPayload := append(make([]byte, 4), ilstBox...)
	metaBox := buildMP4Box("meta", metaPayload)

	udtaBox := buildMP4Box("udta", metaBox)
	moovBox := buildMP4Box("moov", udtaBox)

	ftypBox := buildMP4Box("ftyp", []byte("isom\x00\x00\x02\x00isom"))
	mdatBox := buildMP4Box("mdat", bytes.Repeat([]byte{0xAA}, 256))

	var out bytes.Buffer
	out.Write(ftypBox)
	out.Write(mdatBox)
	out.Write(moovBox)
	return out.Bytes()
}

func TestParseText_SeriesAndMovies(t *testing.T) {
	// Реальный пример тега из ТЗ.
	res := ParseText("Ayda!.S01.E01.2026.WEB-DL.2160p.SDR")
	if !res.Recognized {
		t.Fatal("expected series release to be recognized")
	}
	if res.Spec.Category != domain.CategorySeries || res.Spec.Title != "Ayda!" || res.Spec.Year != 2026 || res.Spec.Season != 1 || res.Spec.Episode != 1 {
		t.Fatalf("unexpected parsed series spec: %+v", res.Spec)
	}

	movie := ParseText("Dune.Part.Two.2024.2160p.WEB-DL.mkv")
	if !movie.Recognized {
		t.Fatal("expected movie release to be recognized")
	}
	if movie.Spec.Category != domain.CategoryMovies || movie.Spec.Title != "Dune Part Two" || movie.Spec.Year != 2024 || movie.Spec.Ext != ".mkv" {
		t.Fatalf("unexpected parsed movie spec: %+v", movie.Spec)
	}

	alt := ParseText("Severance 2x05 1080p.mp4")
	if !alt.Recognized || alt.Spec.Season != 2 || alt.Spec.Episode != 5 || alt.Spec.Title != "Severance" {
		t.Fatalf("unexpected 2x05 parse result: %+v", alt)
	}

	random := ParseText("rw172.mp4")
	if random.Recognized {
		t.Fatalf("expected random filename rw172.mp4 to be unrecognized, got %+v", random)
	}
}

func TestParseChain_FallsBackToCaptionAndMP4Tag(t *testing.T) {
	mp4Bytes := buildTestMP4WithTitle("Ayda!.S01.E01.2026.WEB-DL.2160p.SDR")

	// 1. Случайное имя файла, пустой caption -> должен сработать MP4-тег ©nam.
	res := ParseChain("rw172.mp4", "", bytes.NewReader(mp4Bytes))
	if !res.Recognized || res.Source != "mp4_title" {
		t.Fatalf("expected mp4_title fallback, got %+v", res)
	}
	if res.Spec.Title != "Ayda!" || res.Spec.Season != 1 || res.Spec.Episode != 1 || res.Spec.Year != 2026 || res.Spec.Ext != ".mp4" {
		t.Fatalf("unexpected spec from MP4 tag: %+v", res.Spec)
	}

	// 2. Случайное имя файла, информативный caption -> приоритет у caption перед MP4-тегом.
	resCap := ParseChain("rw172.mp4", "The Matrix (1999)", bytes.NewReader(mp4Bytes))
	if !resCap.Recognized || resCap.Source != "caption" {
		t.Fatalf("expected caption priority over mp4_title, got %+v", resCap)
	}
	if resCap.Spec.Title != "The Matrix" || resCap.Spec.Year != 1999 || resCap.Spec.Category != domain.CategoryMovies || resCap.Spec.Ext != ".mp4" {
		t.Fatalf("unexpected spec from caption: %+v", resCap.Spec)
	}
}
