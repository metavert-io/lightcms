package middleware

import (
	"bytes"
	"strings"
)

// MediaFileTypes are the rich-media and binary types an owner can allow in
// addition to AllowedFileTypes by turning on large media (site config
// large_media_enabled). The value is the Content-Type the file is served with.
// They are off by default: most are opaque to content sniffing, and they are
// usually large.
var MediaFileTypes = map[string]string{
	// 3D and simulation data
	".glb":  "model/gltf-binary",
	".gltf": "model/gltf+json",
	".bin":  "application/octet-stream",
	".ktx2": "image/ktx2",
	".hdr":  "image/vnd.radiance",
	".exr":  "image/x-exr",
	".wasm": "application/wasm",

	// Video
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".webm": "video/webm",
	".mov":  "video/quicktime",

	// Audio
	".mp3":  "audio/mpeg",
	".m4a":  "audio/mp4",
	".ogg":  "audio/ogg",
	".wav":  "audio/wav",
	".flac": "audio/flac",
}

// IsMediaFileType reports whether ext is one of the large-media types.
func IsMediaFileType(ext string) bool {
	_, ok := MediaFileTypes[strings.ToLower(ext)]
	return ok
}

// PrecompressedSuffixes maps the suffix of a precompressed copy of a file to
// its Content-Encoding. "data.bin.br" uploaded next to "data.bin" is sent in
// place of it to clients that accept the encoding.
var PrecompressedSuffixes = map[string]string{
	".br": "br",
	".gz": "gzip",
}

// SplitPrecompressed returns the name without a precompressed suffix and the
// Content-Encoding it stands for ("" when name has no such suffix).
func SplitPrecompressed(name string) (base, encoding string) {
	lower := strings.ToLower(name)
	for suffix, enc := range PrecompressedSuffixes {
		if strings.HasSuffix(lower, suffix) && len(name) > len(suffix) {
			return name[:len(name)-len(suffix)], enc
		}
	}
	return name, ""
}

// MediaSignatureOK checks the first bytes of a media file against the
// signature its extension promises. Types with no fixed signature (.bin,
// .gltf, .mp3 without a tag) pass: nothing in them is run by a browser, and
// they are served with their own Content-Type and nosniff.
func MediaSignatureOK(ext string, head []byte) bool {
	has := func(off int, sig string) bool {
		return len(head) >= off+len(sig) && bytes.Equal(head[off:off+len(sig)], []byte(sig))
	}
	switch strings.ToLower(ext) {
	case ".glb":
		return has(0, "glTF")
	case ".wasm":
		return has(0, "\x00asm")
	case ".ktx2":
		return has(0, "\xabKTX 20\xbb\r\n\x1a\n")
	case ".hdr":
		return has(0, "#?RADIANCE") || has(0, "#?RGBE")
	case ".exr":
		return has(0, "\x76\x2f\x31\x01")
	case ".mp4", ".m4v", ".mov", ".m4a":
		return has(4, "ftyp") || has(4, "moov") || has(4, "mdat") || has(4, "free") || has(4, "wide")
	case ".webm":
		return has(0, "\x1a\x45\xdf\xa3")
	case ".ogg":
		return has(0, "OggS")
	case ".wav":
		return has(0, "RIFF") && has(8, "WAVE")
	case ".flac":
		return has(0, "fLaC")
	case ".gltf":
		t := bytes.TrimLeft(head, " \t\r\n\xef\xbb\xbf")
		return len(t) > 0 && t[0] == '{'
	case ".bin", ".mp3":
		return true
	}
	return false
}
