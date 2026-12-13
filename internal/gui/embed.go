package gui

import "embed"

//go:embed web/index.html web/style.css web/app.js
var webFS embed.FS
