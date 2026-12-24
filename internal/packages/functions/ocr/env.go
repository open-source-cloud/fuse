package ocr

import "os"

// tesseractEnv is the whole environment Tesseract gets, so the engine's secrets are not in it.
func tesseractEnv() []string {
	// One thread per process: OCR_MAX_CONCURRENT is what decides how much CPU is used.
	env := []string{"OMP_THREAD_LIMIT=1", "LC_ALL=C.UTF-8"}
	for _, name := range []string{"PATH", "TESSDATA_PREFIX", "LD_LIBRARY_PATH"} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}
