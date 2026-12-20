package config

import "testing"

func TestGoonseshGenerationChoices(t *testing.T) {
	cfg := InitializeEmpty()
	scan, generate := cfg.GoonseshScanOptions()
	if !scan.ScanGenerateThumbnails || !generate.ScanGenerateThumbnails || !scan.ScanGeneratePhashes || !generate.ScanGenerateCovers {
		t.Fatal("missing defaults")
	}
	cfg.SetInterface(DefaultScanSettings+".scanGenerateThumbnails", false)
	cfg.SetInterface(DefaultGenerateSettings+".sprites", false)
	scan, generate = cfg.GoonseshScanOptions()
	if scan.ScanGenerateThumbnails || !generate.ScanGenerateThumbnails || scan.ScanGenerateSprites || generate.ScanGenerateSprites {
		t.Fatalf("scan=%+v generate=%+v", scan, generate)
	}
	cfg.SetUIConfiguration(map[string]any{"taskDefaults": map[string]any{
		"scan":     map[string]any{"scanGenerateThumbnails": true, "scanGenerateCovers": false},
		"generate": map[string]any{"sprites": true, "phashes": false, "covers": true, "imageThumbnails": true},
	}})
	scan, generate = cfg.GoonseshScanOptions()
	if !scan.ScanGenerateThumbnails || !generate.ScanGenerateThumbnails || !scan.ScanGenerateSprites || !generate.ScanGenerateSprites || scan.ScanGenerateCovers || !generate.ScanGenerateCovers || scan.ScanGeneratePhashes || generate.ScanGeneratePhashes || !scan.ScanGeneratePreviews {
		t.Fatalf("scan=%+v generate=%+v", scan, generate)
	}
	cfg.SetInterface(WriteImageThumbnails, false)
	scan, generate = cfg.GoonseshScanOptions()
	if scan.ScanGenerateThumbnails || generate.ScanGenerateThumbnails {
		t.Fatal("global preference takes precedence")
	}
}

func TestGoonseshStashTaskFormats(t *testing.T) {
	cfg := InitializeEmpty()
	cfg.SetInterface(DefaultScanSettings, ScanMetadataOptions{ScanGenerateCovers: true})
	scan, gen := cfg.GoonseshScanOptions()
	if scan.ScanGenerateThumbnails || !scan.ScanGenerateCovers {
		t.Fatal("typed defaults ignored")
	}
	// One switch moved on Stash's Tasks page saves the rest as off. The previews are still made.
	if !gen.ScanGeneratePreviews || !gen.ScanGenerateSprites || !gen.ScanGeneratePhashes || !gen.ScanGenerateThumbnails {
		t.Fatalf("a scan's unmoved switches turned generating off: %+v", gen)
	}
	cfg.SetInterface(DefaultScanSettings, map[string]any{"scangeneratethumbnails": false})
	scan, gen = cfg.GoonseshScanOptions()
	if scan.ScanGenerateThumbnails || !gen.ScanGenerateThumbnails || !scan.ScanGenerateCovers {
		t.Fatal("saved task ignored")
	}
}
