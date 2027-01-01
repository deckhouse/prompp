// Copyright The Prometheus Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package v1

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/promql/parser"
)

func TestTranslateAST(t *testing.T) {
	const fooSelector = `{
		"type":"vectorSelector","name":"foo",
		"matchers":[{"name":"__name__","type":"=","value":"foo"}],
		"offset":0,"offsetExpr":null,"timestamp":null,"startOrEnd":null,"anchored":false,"smoothed":false
	}`

	testcases := []struct {
		name  string
		query string
		want  string
	}{
		{
			name:  "number literal",
			query: `1.5`,
			want:  `{"type":"numberLiteral","val":"1.5"}`,
		},
		{
			name:  "string literal",
			query: `"foo"`,
			want:  `{"type":"stringLiteral","val":"foo"}`,
		},
		{
			name:  "unary expression",
			query: `-foo`,
			want:  `{"type":"unaryExpr","op":"-","expr":` + fooSelector + `}`,
		},
		{
			name:  "vector selector with matchers, offset and timestamp",
			query: `foo{job=~"a.*",env!="dev"} offset 5m @ 100`,
			want: `{
				"type":"vectorSelector","name":"foo",
				"matchers":[
					{"name":"job","type":"=~","value":"a.*"},
					{"name":"env","type":"!=","value":"dev"},
					{"name":"__name__","type":"=","value":"foo"}
				],
				"offset":300000,"offsetExpr":null,"timestamp":100000,"startOrEnd":null,"anchored":false,"smoothed":false
			}`,
		},
		{
			name:  "matrix selector at the start of the range",
			query: `foo[5m] @ start()`,
			want: `{
				"type":"matrixSelector","name":"foo",
				"matchers":[{"name":"__name__","type":"=","value":"foo"}],
				"range":300000,"rangeExpr":null,"offset":0,"offsetExpr":null,
				"timestamp":null,"startOrEnd":"start","anchored":false,"smoothed":false
			}`,
		},
		{
			name:  "subquery",
			query: `foo[10m:30s] offset 1m`,
			want: `{
				"type":"subquery",
				"expr":` + fooSelector + `,
				"range":600000,"rangeExpr":null,"offset":60000,"offsetExpr":null,
				"step":30000,"stepExpr":null,"timestamp":null,"startOrEnd":null
			}`,
		},
		{
			name:  "function call",
			query: `abs(foo)`,
			want: `{
				"type":"call",
				"func":{"name":"abs","argTypes":["vector"],"variadic":0,"returnType":"vector"},
				"args":[` + fooSelector + `]
			}`,
		},
		{
			name:  "aggregation with a parameter",
			query: `topk without (instance) (3, foo)`,
			want: `{
				"type":"aggregation","op":"topk","grouping":["instance"],"without":true,
				"param":{"type":"numberLiteral","val":"3"},
				"expr":` + fooSelector + `
			}`,
		},
		{
			name:  "binary expression between scalars",
			query: `1 > bool 2`,
			want: `{
				"type":"binaryExpr","op":">","bool":true,"matching":null,
				"lhs":{"type":"numberLiteral","val":"1"},
				"rhs":{"type":"numberLiteral","val":"2"}
			}`,
		},
		{
			name:  "binary expression with vector matching",
			query: `foo + on (job) group_left (env) bar`,
			want: `{
				"type":"binaryExpr","op":"+","bool":false,
				"matching":{
					"card":"many-to-one","labels":["job"],"on":true,"include":["env"],
					"fillValues":{"lhs":null,"rhs":null}
				},
				"lhs":` + fooSelector + `,
				"rhs":{
					"type":"vectorSelector","name":"bar",
					"matchers":[{"name":"__name__","type":"=","value":"bar"}],
					"offset":0,"offsetExpr":null,"timestamp":null,"startOrEnd":null,"anchored":false,"smoothed":false
				}
			}`,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			expr, err := parser.ParseExpr(tc.query)
			require.NoError(t, err)

			got, err := json.Marshal(translateAST(expr))
			require.NoError(t, err)

			require.JSONEq(t, tc.want, string(got))
		})
	}
}
