//go:build winfsp_bundle

package main

import _ "embed"

//go:embed winfsp.msi
var bundledMSI []byte

func init() {
	winfspMSI = bundledMSI
}
