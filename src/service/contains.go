package service

import (
	"context"
	"database/sql"
)

// 少量关键词直接用 SQLite 的 INSTR，批量查询集中读取索引。
const containsBatchThreshold = 12

type keywordNode struct {
	next     map[byte]int
	fallback int
	matches  []int
}

// buildKeywordMatcher builds an Aho–Corasick automaton over literal keyword bytes.
// Match SQLite LOWER's ASCII behavior when English case is ignored.
func buildKeywordMatcher(queries []string, ignoreCase bool) []keywordNode {
	nodes := []keywordNode{{next: map[byte]int{}}}
	for queryIndex, query := range queries {
		state := 0
		for i := 0; i < len(query); i++ {
			letter := searchByte(query[i], ignoreCase)
			next := nodes[state].next[letter]
			if next == 0 {
				next = len(nodes)
				nodes[state].next[letter] = next
				nodes = append(nodes, keywordNode{next: map[byte]int{}})
			}
			state = next
		}
		nodes[state].matches = append(nodes[state].matches, queryIndex)
	}
	queue := make([]int, 0, len(nodes)-1)
	for _, next := range nodes[0].next {
		queue = append(queue, next)
	}
	for i := 0; i < len(queue); i++ {
		state := queue[i]
		for letter, next := range nodes[state].next {
			fallback := keywordTransition(nodes, nodes[state].fallback, letter)
			nodes[next].fallback = fallback
			nodes[next].matches = append(nodes[next].matches, nodes[fallback].matches...)
			queue = append(queue, next)
		}
	}
	return nodes
}

func searchByte(letter byte, ignoreCase bool) byte {
	if ignoreCase && letter >= 'A' && letter <= 'Z' {
		return letter + ('a' - 'A')
	}
	return letter
}

func keywordTransition(nodes []keywordNode, state int, letter byte) int {
	for state != 0 && nodes[state].next[letter] == 0 {
		state = nodes[state].fallback
	}
	return nodes[state].next[letter]
}

func findContainsRows(ctx context.Context, tx *sql.Tx, queries []string, ignoreCase bool) ([][]int64, error) {
	// 按最终的文件、工作表、行号顺序读取键。每行的键连续出现，每个关键词只保留前 200 行。
	rows, err := tx.QueryContext(ctx, `SELECT r.id, k.value
 FROM excel_sheets s CROSS JOIN excel_rows r ON r.sheet_id=s.id
 CROSS JOIN cell_keys k ON k.row_id=r.id
 ORDER BY s.file_path,s.sheet_name,r.row_number,r.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	nodes := buildKeywordMatcher(queries, ignoreCase)
	hits := make([][]int64, len(queries))
	remaining := len(queries)
	for remaining > 0 && rows.Next() {
		var id int64
		var value string
		if err := rows.Scan(&id, &value); err != nil {
			return nil, err
		}
		state := 0
		for i := 0; i < len(value); i++ {
			state = keywordTransition(nodes, state, searchByte(value[i], ignoreCase))
			for _, match := range nodes[state].matches {
				ids := hits[match]
				if len(ids) == searchResultLimit || (len(ids) > 0 && ids[len(ids)-1] == id) {
					continue
				}
				hits[match] = append(ids, id)
				if len(hits[match]) == searchResultLimit {
					remaining--
				}
			}
		}
	}
	return hits, rows.Err()
}
