package environment

import (
	"log"
	"os"
	"path"

	"github.com/joho/godotenv"
	"github.com/oktalz/slides/version"
)

func Load() {
	_ = godotenv.Overload("slides.env")
	_ = godotenv.Overload(".env")
	homeDir, err := os.UserHomeDir()
	if err != nil {
		log.Fatal(err)
	}
	globalENV := path.Join(homeDir, ".present", "present.env")
	_ = godotenv.Overload(globalENV)
	_ = version.Set()
}
