package service

import (
	"context"
	"database/sql"
)

// 少量关键词直接用 SQLite 的 INSTR，达到阈值且总字节受控时改用单次顺序扫描配合预计算 DFA。
const (
	containsBatchThreshold = 4
	containsDFAMaxBytes    = 4096
)

func canUseContainsDFA(queries []string) bool {
	if len(queries) < containsBatchThreshold {
		return false
	}
	total := 0
	for _, q := range queries {
		total += len(q)
		if total > containsDFAMaxBytes {
			return false
		}
	}
	return true
}

type keywordNode struct {
	next     [256]int32
	fallback int32
	matches  []int
}

// buildKeywordMatcher 按关键词的字节构建预计算转移表的 Aho–Corasick 自动机。
// 忽略英文大小写时只折叠 ASCII 字母，与 SQLite LOWER 一致。
func buildKeywordMatcher(queries []string, ignoreCase bool) []keywordNode {
	nodes := make([]keywordNode, 1)
	for queryIndex, query := range queries {
		state := int32(0)
		for i := 0; i < len(query); i++ {
			letter := searchByte(query[i], ignoreCase)
			next := nodes[state].next[letter]
			if next == 0 {
				next = int32(len(nodes))
				nodes[state].next[letter] = next
				nodes = append(nodes, keywordNode{})
			}
			state = next
		}
		nodes[state].matches = append(nodes[state].matches, queryIndex)
	}
	queue := make([]int32, 0, len(nodes))
	for b := 0; b < 256; b++ {
		if next := nodes[0].next[b]; next != 0 {
			queue = append(queue, next)
		}
	}
	for i := 0; i < len(queue); i++ {
		state := queue[i]
		fb := nodes[state].fallback
		for b := 0; b < 256; b++ {
			next := nodes[state].next[b]
			if next != 0 {
				nodes[next].fallback = nodes[fb].next[b]
				if len(nodes[nodes[next].fallback].matches) > 0 {
					nodes[next].matches = append(nodes[next].matches, nodes[nodes[next].fallback].matches...)
				}
				queue = append(queue, next)
			} else {
				nodes[state].next[b] = nodes[fb].next[b]
			}
		}
	}
	if ignoreCase {
		for idx := range nodes {
			for b := 'A'; b <= 'Z'; b++ {
				nodes[idx].next[b] = nodes[idx].next[b+('a'-'A')]
			}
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
		state := int32(0)
		for i := 0; i < len(value); i++ {
			state = nodes[state].next[value[i]]
			matches := nodes[state].matches
			if len(matches) == 0 {
				continue
			}
			for _, match := range matches {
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
