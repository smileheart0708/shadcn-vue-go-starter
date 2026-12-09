package main

import (
	"embed"
	"io/fs"

	"main/internal/httpapi"
)

//go:embed web/dist
var embeddedFrontendDist embed.FS

func frontendFS() (fs.FS, error) {
	return httpapi.EmbeddedFrontend(embeddedFrontendDist, "web/dist")
}
