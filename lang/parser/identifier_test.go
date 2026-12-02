// Mgmt
// Copyright (C) James Shubin and the project contributors
// Written by James Shubin <james@shubin.ca> and the project contributors
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.
//
// Additional permission under GNU GPL version 3 section 7
//
// If you modify this program, or any covered work, by linking or combining it
// with embedded mcl code and modules (and that the embedded mcl code and
// modules which link with this program, contain a copy of their source code in
// the authoritative form) containing parts covered by the terms of any other
// license, the licensors of this program grant you additional permission to
// convey the resulting work. Furthermore, the licensors of this program grant
// the original author, James Shubin, additional permission to update this
// additional permission if he deems it necessary to achieve the goals of this
// additional permission.

package parser_test

import (
	"strings"
	"testing"

	"github.com/purpleidea/mgmt/lang/ast"
	"github.com/purpleidea/mgmt/lang/interpolate"
	"github.com/purpleidea/mgmt/lang/parser"
	langUtil "github.com/purpleidea/mgmt/lang/util"
)

// TestVariableNameRules checks that the three places which decide what a valid
// variable name is all agree. They are the IDENTIFIER pattern in the lexer, the
// ValidateVarName function, and the var_name pattern in the string
// interpolation parser. They can't share the pattern, so this test keeps them
// in sync.
func TestVariableNameRules(t *testing.T) {
	tests := []struct {
		name  string
		valid bool
	}{
		{"a", true},
		{"x1", true},
		{"foo", true},
		{"foo_bar", true},
		{"foo_bar_1", true},
		{"a1_b2_c3", true},
		{"a.b", true},
		{"foo.bar_baz", true},
		{"x1.y2.z3", true},
		{"map", true}, // a keyword which the grammar allows here

		{"", false},
		{"_", false},
		{"_a", false},
		{"a_", false},
		{"a__b", false},
		{"a.b_", false},
		{"a._b", false},
		{"a.b__c", false},
		{"a.1", false},
		{"1a", false},
		{"A", false},
		{"aB", false},
		{"a.B", false},
		{"a..b", false},
		{".a", false},
		{"a.", false},
		{"a-b", false},
		{"a b", false},
	}
	for _, tc := range tests {
		// The lexer and parser, reading the variable in some code.
		lexer := false
		prog, err := parser.LexParse(strings.NewReader("$x = $" + tc.name + "\n"))
		if err == nil {
			bind := prog.(*ast.StmtProg).Body[0].(*ast.StmtBind)
			if v, ok := bind.Value.(*ast.ExprVar); ok && v.Name == tc.name {
				lexer = true
			}
		}

		// The validation of a variable name.
		validate := langUtil.ValidateVarName(tc.name) == nil

		// The string interpolation parser reads the variable in an str.
		interp := false
		if stream, err := interpolate.Parse("${" + tc.name + "}"); err == nil && len(stream) == 1 {
			if v, ok := stream[0].(interpolate.Variable); ok && v.Name == tc.name {
				interp = true
			}
		}

		if lexer != tc.valid || validate != tc.valid || interp != tc.valid {
			t.Errorf("%q should be valid: %t, but the lexer says: %t, ValidateVarName says: %t, and interpolation says: %t", tc.name, tc.valid, lexer, validate, interp)
		}
	}
}
