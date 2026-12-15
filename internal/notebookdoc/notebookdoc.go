// Package notebookdoc reads and edits Jupyter notebook documents in memory.
package notebookdoc

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// Document retains unknown fields on the notebook and its cells across edits.
type Document struct {
	fields map[string]any
	Cells  []Cell
}

type Cell map[string]any

// FromFields takes ownership of a decoded notebook and separates its cells from its other fields.
func FromFields(fields map[string]any) *Document {
	raw, _ := fields["cells"].([]any)
	delete(fields, "cells")
	cells := make([]Cell, 0, len(raw))
	for _, c := range raw {
		if cell, ok := c.(map[string]any); ok {
			cells = append(cells, cell)
		}
	}
	return &Document{fields: fields, Cells: cells}
}

func (d *Document) Encode() ([]byte, error) {
	if d.fields == nil {
		return nil, errors.New("cannot write a null notebook")
	}
	fields := maps.Clone(d.fields)
	fields["cells"] = d.Cells
	data, err := json.MarshalIndent(fields, "", " ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func newCellID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ID falls back to the cell's zero-based position in older notebooks.
func (c Cell) ID(index int) string {
	if id, ok := c["id"].(string); ok && id != "" {
		return id
	}
	return fmt.Sprintf("cell-%d", index)
}

func (d *Document) findCell(id string) int {
	for i, c := range d.Cells {
		if c.ID(i) == id {
			return i
		}
	}
	return -1
}

type Edit struct {
	Mode      string
	CellID    string
	CellType  string
	NewSource string
}

type EditResult struct {
	CellID      string
	IDsAssigned bool
}

var ErrCellNotFound = errors.New("cell not found")

// Apply replaces, inserts or deletes a single cell. An empty mode means replace.
func (d *Document) Apply(edit Edit) (EditResult, error) {
	index := -1
	if edit.CellID != "" {
		if index = d.findCell(edit.CellID); index < 0 {
			return EditResult{}, ErrCellNotFound
		}
	}

	result := EditResult{CellID: edit.CellID}
	switch edit.Mode {
	case "", "replace":
		if index < 0 {
			return EditResult{}, errors.New("cell_id is required to replace a cell")
		}
		cell := d.Cells[index]
		if edit.CellType != "" {
			cell["cell_type"] = edit.CellType
		}
		cell["source"] = edit.NewSource
		cell.resetRun()
		return result, nil
	case "insert":
		if edit.CellType != "code" && edit.CellType != "markdown" {
			return EditResult{}, errors.New("cell_type (code or markdown) is required to insert a cell")
		}
		result.CellID = newCellID()
		cell := Cell{"cell_type": edit.CellType, "id": result.CellID, "metadata": map[string]any{}, "source": edit.NewSource}
		cell.resetRun()
		d.Cells = slices.Insert(d.Cells, index+1, cell)
	case "delete":
		if index < 0 {
			return EditResult{}, errors.New("cell_id is required to delete a cell")
		}
		d.Cells = slices.Delete(d.Cells, index, index+1)
	default:
		return EditResult{}, fmt.Errorf("unknown edit_mode %q; use replace, insert or delete", edit.Mode)
	}

	// Positional ids shift once a cell is inserted or deleted, so pin real ones.
	result.IDsAssigned = d.stampCellIDs()
	return result, nil
}

// stampCellIDs gives each remaining id-less cell an id and raises nbformat_minor
// to at least 5, the first nbformat 4 version with cell ids.
func (d *Document) stampCellIDs() bool {
	stamped := false
	for _, c := range d.Cells {
		if id, _ := c["id"].(string); id == "" {
			c["id"] = newCellID()
			stamped = true
		}
	}
	if minor, _ := d.fields["nbformat_minor"].(float64); stamped && minor < 5 {
		d.fields["nbformat_minor"] = 5
	}
	return stamped
}

func (c Cell) resetRun() {
	if c["cell_type"] == "code" {
		c["outputs"] = []any{}
		c["execution_count"] = nil
		return
	}
	delete(c, "outputs")
	delete(c, "execution_count")
}
