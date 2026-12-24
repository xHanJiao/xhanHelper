package testutil

import (
	"errors"
	"testing"
)

func TestValidateL4MySQLDBName(t *testing.T) {
	ok := []string{"xhan_helper_test", "XHAN_HELPER_TEST", " xhan_helper_test "}
	for _, name := range ok {
		if err := ValidateL4MySQLDBName(name); err != nil {
			t.Errorf("ValidateL4MySQLDBName(%q) unexpected error: %v", name, err)
		}
	}
	bad := []string{"", "xhan_helper", "xhan_helper_dev", "xhan_helper_test_prod", "prod_xhan_helper_test", "xhan_helper_test2", "mysql"}
	for _, name := range bad {
		err := ValidateL4MySQLDBName(name)
		if !errors.Is(err, ErrL4DatabaseNotAllowed) {
			t.Errorf("ValidateL4MySQLDBName(%q) = %v, want ErrL4DatabaseNotAllowed", name, err)
		}
	}
}
