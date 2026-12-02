package stdlib

import (
	_ "embed"
	"os/exec"
	"strings"

	"github.com/ensamuel7/dex/ast"
)

//go:embed cruntime/crypto.c
var cryptoRuntimeBase string

//go:embed cruntime/crypto_digest.c
var cryptoDigestRuntime string

//go:embed cruntime/crypto_verify.c
var cryptoVerifyRuntime string

//go:embed cruntime/crypto_bcrypt.c
var cryptoBcryptRuntime string

// Order matters: the verifier reuses the base64 alphabet table the digest file
// defines, and these are concatenated into one translation unit.
var cryptoRuntime = cryptoRuntimeBase + cryptoDigestRuntime + cryptoVerifyRuntime + cryptoBcryptRuntime

// SHA-256 and HMAC come from OpenSSL, which the ws module already links for
// wss://. Detected the same way, so a build either has both or neither rather
// than half-enabling one from a stray include path.
func detectCryptoFlags() []string {
	return append(detectSSLFlags(), detectXcryptFlags()...)
}

func detectXcryptFlags() []string {
	if exec.Command("pkg-config", "--exists", "libxcrypt").Run() != nil {
		return nil
	}
	flags := []string{"-DDEX_HAS_XCRYPT"}
	if out, err := exec.Command("pkg-config", "--cflags", "libxcrypt").Output(); err == nil {
		flags = append(flags, strings.Fields(strings.TrimSpace(string(out)))...)
	}
	if out, err := exec.Command("pkg-config", "--libs", "libxcrypt").Output(); err == nil {
		flags = append(flags, strings.Fields(strings.TrimSpace(string(out)))...)
	} else {
		flags = append(flags, "-lcrypt")
	}
	return flags
}

func detectSSLFlags() []string {
	out, err := exec.Command("pkg-config", "--cflags", "openssl").Output()
	if err != nil {
		return nil
	}
	flags := []string{"-DDEX_HAS_SSL"}
	flags = append(flags, strings.Fields(strings.TrimSpace(string(out)))...)
	if libs, err := exec.Command("pkg-config", "--libs", "openssl").Output(); err == nil {
		flags = append(flags, strings.Fields(strings.TrimSpace(string(libs)))...)
	} else {
		flags = append(flags, "-lssl", "-lcrypto")
	}
	return flags
}

func init() {
	Register(&Module{
		Name: "crypto",
		Funcs: map[string]FuncDef{
			"uuid": {
				Params:     []ast.Type{},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_uuid",
				Doc:        "Generate a random UUID v4 string from the system entropy source. Returns \"\" if that source cannot be read, rather than a guessable id.",
			},
			"randomHex": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"bytes"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_random_hex",
				Doc:        "That many random bytes from the system entropy source, as lowercase hex: a session or invite token. 32 bytes is the usual size. Returns \"\" if the source cannot be read.",
			},
			"hashPassword": {
				Params:     []ast.Type{ast.TypeString},
				ParamNames: []string{"password"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_hash_password",
				RawParams:  []int{0},
				RawReturn:  true,
				Doc:        "Hash a password for storing: PBKDF2-HMAC-SHA-256, a random salt, 600000 iterations, as pbkdf2-sha256$<iterations>$<salt>$<hash>. Needs OpenSSL.",
			},
			"verifyPassword": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString},
				ParamNames: []string{"password", "stored"},
				ReturnType: ast.TypeBool,
				CName:      "dex_crypto_verify_password",
				RawParams:  []int{0, 1},
				Doc:        "Whether a password matches a hash from hashPassword, compared in constant time. False for a malformed hash, and without OpenSSL.",
			},
			"bcryptHash": {
				Params:     []ast.Type{ast.TypeString, ast.TypeInt},
				ParamNames: []string{"password", "cost"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_bcrypt_hash",
				RawParams:  []int{0},
				RawReturn:  true,
				Doc:        "Hash a password with bcrypt at a cost from 4 to 31 (10 is common), as $2b$<cost>$<salt><hash>, for systems whose stored hashes are already bcrypt. \"\" for a cost out of range, a password containing a NUL byte, or a build without libxcrypt. bcrypt reads only the first 72 bytes of a password. New systems should prefer hashPassword.",
			},
			"bcryptVerify": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString},
				ParamNames: []string{"password", "stored"},
				ReturnType: ast.TypeBool,
				CName:      "dex_crypto_bcrypt_verify",
				RawParams:  []int{0, 1},
				Doc:        "Whether a password matches a bcrypt hash ($2a$, $2b$ or $2y$), compared in constant time. False for a malformed hash, a password containing a NUL byte, and without libxcrypt.",
			},
			"bcryptVerifyAll": {
				Params:     []ast.Type{ast.TypeArrayString, ast.TypeArrayString},
				ParamNames: []string{"passwords", "stored"},
				ReturnType: ast.TypeArrayBool,
				CName:      "dex_crypto_bcrypt_verify_all",
				Doc:        "bcryptVerify for each passwords[i] against stored[i], computed side by side: four passwords take about 1.5 times as long as one, so a batch of logins costs well under half the CPU per password. The same answers as bcryptVerify, which handles any pair this cannot (passwords with bytes over 127 among them). One bool per password; false where stored has no entry.",
			},
			"encrypt": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString},
				ParamNames: []string{"keyHex", "plaintext"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_encrypt",
				RawParams:  []int{0, 1},
				RawReturn:  true,
				Doc:        "Encrypt a secret for storing: AES-256-GCM with a fresh nonce, as base64. The key is 32 bytes as 64 hex digits, from randomHex(32). Returns \"\" for a bad key. Needs OpenSSL.",
			},
			"decrypt": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString},
				ParamNames: []string{"keyHex", "sealed"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_decrypt",
				RawParams:  []int{0, 1},
				RawReturn:  true,
				Doc:        "Decrypt what encrypt produced. Returns \"\" for a wrong key or input that was altered or cut short. Binary-safe. Needs OpenSSL.",
			},
			"base64Encode": {
				Params:     []ast.Type{ast.TypeString},
				ParamNames: []string{"data"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_base64_encode",
				RawParams:  []int{0},
				RawReturn:  true,
				Doc:        "Base64-encode a string. Binary-safe: NUL bytes are encoded, not truncated.",
			},
			"base64Decode": {
				Params:     []ast.Type{ast.TypeString},
				ParamNames: []string{"encoded"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_base64_decode",
				RawParams:  []int{0},
				RawReturn:  true,
				Doc:        "Decode base64. Binary-safe: the result may contain NUL bytes.",
			},
			"base64UrlDecode": {
				Params:     []ast.Type{ast.TypeString},
				ParamNames: []string{"encoded"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_base64url_decode",
				RawParams:  []int{0},
				RawReturn:  true,
				Doc:        "Decode base64url (RFC 4648 §5) — the '-' and '_' alphabet JWTs are written in, with padding optional. Binary-safe. base64Decode skips those two characters instead of decoding them, so a token decoded with it comes back the wrong length.",
			},
			"verifyRs256": {
				Params: []ast.Type{ast.TypeString, ast.TypeString, ast.TypeString, ast.TypeString},
				// The public key arrives as its two numbers rather than as a
				// PEM, because a JWKS document has no PEM in it.
				ParamNames: []string{"message", "signature", "modulus", "exponent"},
				ReturnType: ast.TypeBool,
				CName:      "dex_crypto_verify_rs256",
				RawParams:  []int{0, 1, 2, 3},
				Doc:        "Verify an RS256 signature — RSASSA-PKCS1-v1_5 over SHA-256 — against an RSA public key given as its raw modulus and exponent, which is what a JWK's 'n' and 'e' are once base64UrlDecode has run over them. What checking a Google or Apple ID token needs. False on any failure, including a build without OpenSSL. Needs OpenSSL.",
			},
			"signRs256": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString},
				ParamNames: []string{"message", "privateKeyPem"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_sign_rs256",
				RawParams:  []int{0, 1},
				RawReturn:  true,
				Doc:        "Sign a message with RS256 — RSASSA-PKCS1-v1_5 over SHA-256 — using an RSA private key in PEM form, returning unpadded base64url: a JWS signature as written, so the result is a token's third segment. The private half of verifyRs256, and what minting a Google service-account assertion needs, which is the only way to reach Firebase Cloud Messaging v1. The PEM must have real newlines, not the \\n escapes a JSON key file writes. Empty on any failure, including a build without OpenSSL. Needs OpenSSL.",
			},
			"sha256Hex": {
				Params:     []ast.Type{ast.TypeString},
				ParamNames: []string{"data"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_sha256_hex",
				RawParams:  []int{0},
				RawReturn:  true,
				Doc:        "SHA-256 of a string, as lowercase hex. Needs OpenSSL.",
			},
			"hmacSha256Hex": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString},
				ParamNames: []string{"key", "message"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_hmac_sha256_hex",
				RawParams:  []int{0, 1},
				RawReturn:  true,
				Doc:        "HMAC-SHA-256, as lowercase hex. Needs OpenSSL.",
			},
			"hmacSha256HexKey": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString},
				ParamNames: []string{"keyHex", "message"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_hmac_sha256_hex_key",
				RawParams:  []int{0, 1},
				RawReturn:  true,
				Doc:        "HMAC-SHA-256 under a key given as hex, as lowercase hex: a key that is itself a digest, so MACs chain, as AWS Signature Version 4 derives its signing key through four. \"\" for a key that is not hex. Needs OpenSSL.",
			},
			"hmacSha256B64Url": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString},
				ParamNames: []string{"key", "message"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_hmac_sha256_b64url",
				RawParams:  []int{0, 1},
				RawReturn:  true,
				Doc:        "HMAC-SHA-256, as unpadded base64url. The encoding a JWS signature is written in, so an HS256 token's third segment compares against this directly — no decoding on the verify path. Compare with crypto.secureEquals. Needs OpenSSL.",
			},

			"hmacSha1Hex": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString},
				ParamNames: []string{"key", "message"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_hmac_sha1_hex",
				RawParams:  []int{0, 1},
				RawReturn:  true,
				Doc:        "HMAC-SHA-1, as lowercase hex. Only for protocols that require it, such as TOTP; prefer hmacSha256Hex otherwise. Needs OpenSSL.",
			},
			"base32Encode": {
				Params:     []ast.Type{ast.TypeString},
				ParamNames: []string{"data"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_base32_encode",
				RawParams:  []int{0},
				RawReturn:  true,
				Doc:        "RFC 4648 base32, upper case and unpadded: how authenticator apps take a TOTP secret. Binary-safe.",
			},
			"base32Decode": {
				Params:     []ast.Type{ast.TypeString},
				ParamNames: []string{"text"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_base32_decode",
				RawParams:  []int{0},
				RawReturn:  true,
				Doc:        "Decode base32, ignoring case, spaces, hyphens and '=' padding. Returns \"\" if any other character appears. The result may contain any bytes.",
			},
			"randomBase32": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"bytes"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_random_base32",
				RawReturn:  true,
				Doc:        "That many random bytes from the system entropy source, as base32: a TOTP secret. 20 bytes (32 characters) is the usual size. Returns \"\" if the source cannot be read or bytes is not 1 to 1024.",
			},
			"totp": {
				Params:     []ast.Type{ast.TypeString, ast.TypeLong},
				ParamNames: []string{"secret", "unixSeconds"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_totp",
				RawParams:  []int{0},
				RawReturn:  true,
				Doc:        "The six-digit RFC 6238 code for a base32 secret at a time: 30-second steps, HMAC-SHA-1, what authenticator apps show. Accept the step before and after time.unixNow() for clock drift, and compare with crypto.secureEquals. Returns \"\" for an empty or invalid secret. Needs OpenSSL.",
			},
			"hmacSha512Hex": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString},
				ParamNames: []string{"key", "message"},
				ReturnType: ast.TypeString,
				CName:      "dex_crypto_hmac_sha512_hex",
				RawParams:  []int{0, 1},
				RawReturn:  true,
				Doc:        "HMAC-SHA512 of a message under a key, as lowercase hex. What Paystack signs webhooks with.",
			},
			"secureEquals": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString},
				ParamNames: []string{"a", "b"},
				ReturnType: ast.TypeBool,
				CName:      "dex_crypto_secure_equals",
				// Both sides come through as DexString* so the compare can use
				// the stored length — a hex digest has no interior NUL, but a
				// token compared by strlen would stop at one.
				RawParams: []int{0, 1},
				Doc:       "Compares two strings in time that does not depend on how much of a prefix matched. For signatures and tokens, where == leaks a prefix an attacker can walk.",
			}},
		CFlags:   detectCryptoFlags(),
		CRuntime: cryptoRuntime,
	})
}
