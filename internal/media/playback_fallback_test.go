package media

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"testing"

	"github.com/beilunyang/openhongguo/sdk/model"
)

func TestExtractFallbackAPI(t *testing.T) {
	t.Run("direct string", func(t *testing.T) {
		raw := []byte(`{"data":{"video_model":"{\"fallback_api\":\"https://vas-lf-x.snssdk.com/video/fplay/x?codec_type=4\"}"}}`)
		got := extractFallbackAPI(raw)
		if got == "" {
			t.Fatal("expected fallback_api url")
		}
	})

	t.Run("nested object", func(t *testing.T) {
		raw := []byte(`{"fallback_api":{"fallback_api":"https://vas-lf-x.snssdk.com/video/fplay/y?codec_type=4"}}`)
		got := extractFallbackAPI(raw)
		if got != "https://vas-lf-x.snssdk.com/video/fplay/y?codec_type=4" {
			t.Fatalf("unexpected url: %q", got)
		}
	})

	t.Run("missing", func(t *testing.T) {
		if got := extractFallbackAPI([]byte(`{"code":0,"data":{}}`)); got != "" {
			t.Fatalf("expected empty, got %q", got)
		}
	})
}

func TestFallbackItemProtection(t *testing.T) {
	t.Run("gear_des_key and check_info alone are clear", func(t *testing.T) {
		it := fallbackItem{
			GearDESKey: "0:MP4|1:normal|2:h265_hvc1|4:360p",
			CheckInfo:  json.RawMessage(`{"check_info":"c:0-105797-c9fb"}`),
		}
		protected, method := it.protection()
		if protected {
			t.Fatal("gear_des_key/check_info alone must not be protected")
		}
		if method != "" {
			t.Fatalf("unexpected method %q", method)
		}
	})

	t.Run("encrypt with kid and wrapped key is protected", func(t *testing.T) {
		it := fallbackItem{
			Encrypt:    json.RawMessage(`true`),
			Kid:        "6aebe805476d5aa2363bef8a0002d0fb",
			SpadeA:     "lbwb9Uu+AfB/vDL3fbgy8E+2BctJhjLJfbE0zHmABs14tTC0tA==",
			Encryption: "cenc-aes-ctr",
		}
		protected, method := it.protection()
		if !protected {
			t.Fatal("explicit encrypt/kid/spade_a must be protected")
		}
		if method != "cenc-aes-ctr" {
			t.Fatalf("unexpected method %q", method)
		}
		if it.wrappedKey() != it.SpadeA {
			t.Fatal("wrappedKey should fall back to top-level spade_a")
		}
	})

	t.Run("encrypt_info nested wins", func(t *testing.T) {
		it := fallbackItem{
			EncryptInfo: json.RawMessage(`{"encrypt":true,"kid":"k1","spade_a":"nested-wrapped","encryption_method":"cenc-aes-ctr"}`),
		}
		protected, _ := it.protection()
		if !protected {
			t.Fatal("encrypt_info nested must be protected")
		}
		if it.wrappedKey() != "nested-wrapped" {
			t.Fatal("wrappedKey should read encrypt_info.spade_a")
		}
	})
}

func TestHasDecodableStream(t *testing.T) {
	stub := func(codecs ...string) *model.Playback {
		pb := &model.Playback{}
		for _, c := range codecs {
			pb.Streams = append(pb.Streams, model.Stream{Codec: c, URL: "https://cdn.example/x.mp4"})
		}
		return pb
	}

	t.Run("bytevc2 only is undecodable", func(t *testing.T) {
		if hasDecodableStream(stub("bytevc2", "bytevc2")) {
			t.Fatal("bytevc2 should be reported undecodable")
		}
	})

	t.Run("bytevc1 is decodable", func(t *testing.T) {
		if !hasDecodableStream(stub("bytevc2", "bytevc1")) {
			t.Fatal("bytevc1 should be reported decodable")
		}
	})

	t.Run("empty model", func(t *testing.T) {
		if hasDecodableStream(nil) {
			t.Fatal("nil model must be undecodable")
		}
	})
}

func TestIsUnsupportedCodec(t *testing.T) {
	unsupported := []string{"bytevc2", "bvc2", "vvc", "vvc1", "vvi1", "h266", " BYTEVC2 "}
	for _, c := range unsupported {
		if !isUnsupportedCodec(c) {
			t.Errorf("%q should be unsupported", c)
		}
	}
	supported := []string{"bytevc1", "h264", "avc1", "h265", "hvc1", "hevc", ""}
	for _, c := range supported {
		if isUnsupportedCodec(c) {
			t.Errorf("%q should be supported", c)
		}
	}
}

func TestAllowedFallbackAPIURL(t *testing.T) {
	allowed := []string{
		"https://vas-lf-x.snssdk.com/video/fplay/x",
		"https://v26-reading-videocdn302.qznovelvod.com/path",
	}
	for _, a := range allowed {
		u, _ := url.Parse(a)
		if !allowedFallbackAPIURL(u) {
			t.Errorf("expected allowed: %s", a)
		}
	}
	denied := []string{
		"http://vas-lf-x.snssdk.com/video/fplay/x",
		"https://evil.example.com/x",
		"https://snssdk.com.evil.com/x",
	}
	for _, d := range denied {
		u, _ := url.Parse(d)
		if allowedFallbackAPIURL(u) {
			t.Errorf("expected denied: %s", d)
		}
	}
}

// sealURL wraps a plain URL in the 0xa8 key_seed envelope the decoder opens.
func sealURL(t *testing.T, seed, plain string) string {
	t.Helper()
	seedBytes, err := decodeURLBase64(seed)
	if err != nil {
		t.Fatal(err)
	}
	first := sha512.Sum512(seedBytes)
	key := sha512.Sum512(append(first[:], urlSeedConstants...))
	block, err := aes.NewCipher(key[:16])
	if err != nil {
		t.Fatal(err)
	}
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	buf := append([]byte(plain), bytes.Repeat([]byte{byte(pad)}, pad)...)
	cipher.NewCBCEncrypter(block, key[16:32]).CryptBlocks(buf, buf)
	return base64.StdEncoding.EncodeToString(append([]byte{0xa8, 0, 1, 0}, buf...))
}

func TestParseFallbackVideoModel(t *testing.T) {
	seed := base64.StdEncoding.EncodeToString([]byte("fixture-seed-0123456789"))
	plainURL := "https://cdn.example/pugc-1080.mp4"
	envelope := sealURL(t, seed, plainURL)

	body := []byte(`{
		"video_id": "v-test",
		"video_duration": 96.0,
		"url_expire": 1999999999,
		"key_seed": "` + seed + `",
		"video_list": {
			"video_1": {
				"main_url": "` + envelope + `",
				"video_meta": {"definition":"360p","quality":"normal","codec_type":"bytevc1","vwidth":640,"vheight":360,"bitrate":264958,"size":2074719},
				"gear_des_key": "0:MP4|1:normal|2:h265_hvc1|4:360p",
				"check_info": {"check_info":"c:0-105797-c9fb"}
			},
			"video_2": {
				"main_url": "https://cdn.example/enc.mp4",
				"encrypt": true,
				"kid": "k1",
				"spade_a": "wrapped-key",
				"encryption_method": "cenc-aes-ctr",
				"video_meta": {"definition":"480p","codec_type":"bytevc1"}
			}
		}
	}`)

	pb, err := parseFallbackVideoModel(body, "ep-1")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if pb.VideoID != "v-test" {
		t.Fatalf("video_id: %q", pb.VideoID)
	}
	if pb.DurationSeconds != 96 {
		t.Fatalf("duration: %d", pb.DurationSeconds)
	}
	if len(pb.Streams) != 2 {
		t.Fatalf("streams: %d", len(pb.Streams))
	}

	// 明文流：0xa8 信封解出明文地址，不受保护。
	clear := pb.Streams[0]
	if clear.URL != plainURL {
		t.Fatalf("decoded URL: %q", clear.URL)
	}
	if clear.Protected {
		t.Fatal("first stream must be clear")
	}
	if clear.Codec != "bytevc1" || clear.Definition != "360p" {
		t.Fatalf("mapped fields: %+v", clear)
	}

	// 加密流：受保护。
	enc := pb.Streams[1]
	if !enc.Protected {
		t.Fatal("second stream must be protected")
	}
	// 一明一密：参照口径仅在全部流加密时把整集标记为 Protected 并挂 KeyMaterial。
	if pb.Protected {
		t.Fatal("mixed clear/encrypted must not mark whole playback protected")
	}
	if pb.KeyMaterial != "" {
		t.Fatalf("mixed playback must not carry key material, got %q", pb.KeyMaterial)
	}
}

func TestParseFallbackVideoModelAllEncrypted(t *testing.T) {
	body := []byte(`{
		"video_id": "v-enc",
		"video_duration": 60,
		"video_list": [{
			"main_url": "https://cdn.example/a.mp4",
			"encrypt": true,
			"kid": "k1",
			"spade_a": "wrapped",
			"encryption_method": "cenc-aes-ctr",
			"video_meta": {"codec_type":"bytevc1"}
		}]
	}`)
	pb, err := parseFallbackVideoModel(body, "ep-2")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !pb.Protected {
		t.Fatal("all encrypted playback must be marked protected")
	}
	if pb.KeyMaterial != "wrapped" {
		t.Fatalf("key material: %q", pb.KeyMaterial)
	}
}

func TestFallbackCodecCandidatesOrder(t *testing.T) {
	want := [][2]string{
		{"1", "h264"},
		{"0", "h264"},
		{"3", ""},
	}
	if len(fallbackCodecCands) != len(want) {
		t.Fatalf("candidates count = %d, want %d", len(fallbackCodecCands), len(want))
	}
	for i, c := range fallbackCodecCands {
		if c.codecType != want[i][0] || c.forceCodec != want[i][1] {
			t.Fatalf("candidate %d = (%q, %q), want (%q, %q)", i, c.codecType, c.forceCodec, want[i][0], want[i][1])
		}
	}
}

func TestRelaxClearStreams(t *testing.T) {
	t.Run("misjudged clear PUGC is downgraded", func(t *testing.T) {
		pb := &model.Playback{
			Protected:   true, // SDK 严口径误判
			KeyMaterial: "",
			Streams: []model.Stream{
				{URL: "https://cdn.example/a.mp4", Protected: true, Encryption: ""},
			},
		}
		relaxClearStreams(pb)
		if pb.Protected || pb.KeyMaterial != "" {
			t.Fatalf("plaintext must be relaxed: protected=%v key=%q", pb.Protected, pb.KeyMaterial)
		}
		if pb.Streams[0].Protected || pb.Streams[0].Encryption != "" {
			t.Fatalf("stream must be relaxed: protected=%v enc=%q", pb.Streams[0].Protected, pb.Streams[0].Encryption)
		}
		if pb.Streams[0].URL == "" {
			t.Fatal("plaintext stream URL must be preserved")
		}
	})

	t.Run("real encrypted with key material kept", func(t *testing.T) {
		pb := &model.Playback{
			Protected:   true,
			KeyMaterial: "wrapped",
			Streams: []model.Stream{
				{URL: "https://cdn.example/a.mp4", Protected: true, Encryption: "cenc-aes-ctr"},
			},
		}
		relaxClearStreams(pb)
		if !pb.Protected || pb.KeyMaterial != "wrapped" {
			t.Fatal("real protected playback must not be relaxed")
		}
	})

	t.Run("real encrypted with method kept", func(t *testing.T) {
		pb := &model.Playback{
			Protected:   true,
			KeyMaterial: "",
			Streams: []model.Stream{
				{URL: "https://cdn.example/a.mp4", Protected: true, Encryption: "cenc-aes-ctr"},
			},
		}
		relaxClearStreams(pb)
		if !pb.Protected || pb.Streams[0].Encryption == "" {
			t.Fatal("stream carrying encryption method must not be relaxed")
		}
	})

	t.Run("nil safe", func(t *testing.T) {
		relaxClearStreams(nil)
	})
}
