package model

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateNoNestedContainers(t *testing.T) {
	mustContent := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	t.Run("flat container is fine", func(t *testing.T) {
		els := []Element{{
			ID: "c1", Type: "container",
			Content: mustContent(ContainerContent{
				Children: []Element{{ID: "t1", Type: "text"}},
			}),
		}}
		if err := ValidateNoNestedContainers(els); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("nested container is rejected", func(t *testing.T) {
		els := []Element{{
			ID: "c1", Type: "container",
			Content: mustContent(ContainerContent{
				Children: []Element{{ID: "c2", Type: "container"}},
			}),
		}}
		err := ValidateNoNestedContainers(els)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if !strings.Contains(err.Error(), "c1") || !strings.Contains(err.Error(), "c2") {
			t.Fatalf("error should reference both ids: %v", err)
		}
	})

	t.Run("non-container elements ignored", func(t *testing.T) {
		els := []Element{{ID: "t1", Type: "text"}}
		if err := ValidateNoNestedContainers(els); err != nil {
			t.Fatalf("unexpected: %v", err)
		}
	})

	t.Run("container cell with text child is fine", func(t *testing.T) {
		els := []Element{{
			ID: "tab1", Type: "table",
			Content: mustContent(TableContent{
				Rows: []TableRow{{Cells: []TableCell{{
					Mode:     "container",
					Elements: []Element{{ID: "t1", Type: "text"}},
				}}}},
			}),
		}}
		if err := ValidateNoNestedContainers(els); err != nil {
			t.Fatalf("unexpected: %v", err)
		}
	})

	t.Run("container cell with nested container is rejected", func(t *testing.T) {
		els := []Element{{
			ID: "tab1", Type: "table",
			Content: mustContent(TableContent{
				Rows: []TableRow{{Cells: []TableCell{{
					Mode:     "container",
					Elements: []Element{{ID: "c2", Type: "container"}},
				}}}},
			}),
		}}
		err := ValidateNoNestedContainers(els)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if !strings.Contains(err.Error(), "tab1") || !strings.Contains(err.Error(), "c2") {
			t.Fatalf("error should reference both ids: %v", err)
		}
	})

	t.Run("container cell with nested table is rejected", func(t *testing.T) {
		els := []Element{{
			ID: "tab1", Type: "table",
			Content: mustContent(TableContent{
				Rows: []TableRow{{Cells: []TableCell{{
					Mode:     "container",
					Elements: []Element{{ID: "tab2", Type: "table"}},
				}}}},
			}),
		}}
		err := ValidateNoNestedContainers(els)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
	})

	t.Run("container with table child is rejected", func(t *testing.T) {
		els := []Element{{
			ID: "c1", Type: "container",
			Content: mustContent(ContainerContent{
				Children: []Element{{ID: "tab1", Type: "table"}},
			}),
		}}
		err := ValidateNoNestedContainers(els)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
	})

	t.Run("markdown cell never validated for elements", func(t *testing.T) {
		// A markdown cell with stray elements is ignored (no Mode set).
		els := []Element{{
			ID: "tab1", Type: "table",
			Content: mustContent(TableContent{
				Rows: []TableRow{{Cells: []TableCell{{
					// no Mode → markdown
					Elements: []Element{{ID: "c2", Type: "container"}},
				}}}},
			}),
		}}
		if err := ValidateNoNestedContainers(els); err != nil {
			t.Fatalf("unexpected: %v", err)
		}
	})
}
