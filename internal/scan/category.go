package scan

import (
	"path/filepath"
	"strings"
)

// Category names. These double as the folder names created when you "group"
// loose files by type, and as the buckets in the overview summary.
const (
	CatImages     = "Images"
	CatVideos     = "Videos"
	CatAudio      = "Audio"
	CatDocuments  = "Documents"
	CatArchives   = "Archives"
	CatInstallers = "Installers"
	CatCode       = "Code"
	CatData       = "Data"
	CatFolder     = "Folders"
	CatOther      = "Other"
)

// extCategory maps a lowercased extension (including the dot) to a category.
//
// This table is the main "business logic" knob of the tool: edit it to change
// how YOUR files are grouped and summarized. Unknown extensions fall through
// to CatOther and are intentionally left in place during grouping.
var extCategory = map[string]string{
	// Images
	".jpg": CatImages, ".jpeg": CatImages, ".png": CatImages, ".gif": CatImages,
	".webp": CatImages, ".bmp": CatImages, ".tiff": CatImages, ".tif": CatImages,
	".svg": CatImages, ".heic": CatImages, ".ico": CatImages, ".avif": CatImages,
	// Videos
	".mp4": CatVideos, ".mov": CatVideos, ".mkv": CatVideos, ".avi": CatVideos,
	".webm": CatVideos, ".flv": CatVideos, ".m4v": CatVideos, ".wmv": CatVideos,
	// Audio
	".mp3": CatAudio, ".wav": CatAudio, ".flac": CatAudio, ".aac": CatAudio,
	".m4a": CatAudio, ".ogg": CatAudio, ".opus": CatAudio,
	// Documents
	".pdf": CatDocuments, ".doc": CatDocuments, ".docx": CatDocuments,
	".xls": CatDocuments, ".xlsx": CatDocuments, ".ppt": CatDocuments,
	".pptx": CatDocuments, ".txt": CatDocuments, ".md": CatDocuments,
	".rtf": CatDocuments, ".odt": CatDocuments, ".pages": CatDocuments,
	".key": CatDocuments, ".numbers": CatDocuments, ".epub": CatDocuments,
	// Archives
	".zip": CatArchives, ".tar": CatArchives, ".gz": CatArchives, ".tgz": CatArchives,
	".bz2": CatArchives, ".7z": CatArchives, ".rar": CatArchives, ".xz": CatArchives,
	".zst": CatArchives,
	// Installers / disk images
	".dmg": CatInstallers, ".pkg": CatInstallers, ".exe": CatInstallers,
	".msi": CatInstallers, ".deb": CatInstallers, ".rpm": CatInstallers,
	".appimage": CatInstallers, ".iso": CatInstallers,
	// Code / config
	".go": CatCode, ".py": CatCode, ".js": CatCode, ".ts": CatCode, ".jsx": CatCode,
	".tsx": CatCode, ".c": CatCode, ".h": CatCode, ".cpp": CatCode, ".rs": CatCode,
	".java": CatCode, ".rb": CatCode, ".sh": CatCode, ".html": CatCode, ".css": CatCode,
	".json": CatCode, ".yaml": CatCode, ".yml": CatCode, ".toml": CatCode,
	// Data
	".csv": CatData, ".tsv": CatData, ".sql": CatData, ".db": CatData,
	".sqlite": CatData, ".parquet": CatData, ".xml": CatData,
}

// Categorize returns the category for a directory entry. Directories are
// always CatFolder; files are classified by extension.
func Categorize(name string, isDir bool) string {
	if isDir {
		return CatFolder
	}
	ext := strings.ToLower(filepath.Ext(name))
	// A dotfile whose whole name is a known "extension" (".md", ".json") is a
	// hidden config file, not a document — don't classify it by that suffix.
	if len(ext) == len(name) {
		return CatOther
	}
	if c, ok := extCategory[ext]; ok {
		return c
	}
	return CatOther
}
