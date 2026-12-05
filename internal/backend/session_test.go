package backend

import (
	"encoding/json"
	"reflect"
	"testing"
)

// Every field backend.json keeps of a tab reaches the page, with the same
// key, including one added later.
func TestViewCarriesEverySavedField(t *testing.T) {
	var saved SavedTab
	v := reflect.ValueOf(&saved).Elem()
	for i := range v.NumField() {
		switch f := v.Field(i); f.Kind() {
		case reflect.String:
			f.SetString("x")
		case reflect.Slice:
			f.Set(reflect.ValueOf([]string{"x"}))
		case reflect.Struct:
			f.Set(reflect.ValueOf(StartupMessage{Enabled: true, Message: "x"}))
		default:
			t.Fatalf("set %s: a %s", v.Type().Field(i).Name, f.Kind())
		}
	}
	var file, page map[string]any
	data, _ := json.Marshal(&Session{SavedTab: saved})
	_ = json.Unmarshal(data, &file)
	data, _ = json.Marshal((&Session{SavedTab: saved}).View())
	_ = json.Unmarshal(data, &page)
	if len(file) != v.NumField() {
		t.Errorf("backend.json keys %v", file)
	}
	for k, want := range file {
		if !reflect.DeepEqual(page[k], want) {
			t.Errorf("%s: the page gets %v, backend.json %v", k, page[k], want)
		}
	}
}
