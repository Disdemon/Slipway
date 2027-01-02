package compose

import "testing"

// Compose takes a path that ends in a slash; DokForge's own must not.
func TestVolumePathEndsInSlash(t *testing.T) {
	f, err := Load([]byte("services:\n  app:\n    image: example/app:1\n    volumes: [data:/var/lib/app/]\nvolumes:\n  data:\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, warnings := Translate(f, Source{})
	if len(warnings) != 0 || len(plans) != 1 || len(plans[0].Spec.Volumes) != 1 || plans[0].Spec.Volumes[0].Path != "/var/lib/app" {
		t.Errorf("%+v %q", plans, warnings)
	}
}
