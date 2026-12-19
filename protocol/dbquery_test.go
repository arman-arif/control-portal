package protocol

import "testing"

func TestDBQueryValidate(t *testing.T) {
	if err := (DBQuery{Database: "shop", SQL: "SELECT 1"}).Validate(); err != nil {
		t.Fatal(err)
	}
	for _, q := range []DBQuery{{Database: "Shop", SQL: "SELECT 1"}, {Database: "mysql", SQL: "SELECT 1"}, {Database: "shop"}, {Database: "shop", SQL: "\xff"}} {
		if q.Validate() == nil {
			t.Errorf("%+v passed", q)
		}
	}
}
