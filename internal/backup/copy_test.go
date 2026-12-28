package backup

import (
	"strings"
	"testing"
)

func TestCopyCommand(t *testing.T) {
	good := Source{Host: " 203.0.113.10 ", Port: 5432, Password: `p"w\ $(x)`}
	cmd, input, err := CopyCommand("postgres", good)
	if err != nil || input != "203.0.113.10\n5432\n\n"+good.Password+"\n\n" {
		t.Fatalf("%q %v", input, err)
	}
	if strings.Contains(strings.Join(cmd, " "), good.Password) {
		t.Error("the password is on the command line")
	}
	for name, s := range map[string]Source{
		"no host": {Port: 1}, "an option": {Host: "-x", Port: 1}, "a URL": {Host: "https://a.example.com", Port: 1}, "no port": {Host: "a"},
		"two lines": {Host: "a", Port: 1, Password: "a\nb"}, "a connection string": {Host: "a", Port: 1, Database: "host=b"},
	} {
		if _, _, err := CopyCommand("mysql", s); err == nil {
			t.Errorf("%s is taken", name)
		}
	}
	if _, _, err := CopyCommand("garage", good); err == nil {
		t.Error("files are copied as a database")
	}
}
