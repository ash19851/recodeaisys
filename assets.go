// Package assets embeds the adapter files that `recall install` releases
// onto the local machine. It lives at the repository root because go:embed
// cannot reference parent directories, and adapters/ sits outside any
// internal package. adapters/ stays the single source of truth.
package assets

import _ "embed"

// KimiHook is adapters/kimi-code/recall-hook.sh.
//
//go:embed adapters/kimi-code/recall-hook.sh
var KimiHook []byte

// ZcodeHook is adapters/zcode/recall-hook.sh.
//
//go:embed adapters/zcode/recall-hook.sh
var ZcodeHook []byte

// OpencodePlugin is adapters/opencode/recall.js.
//
//go:embed adapters/opencode/recall.js
var OpencodePlugin []byte
