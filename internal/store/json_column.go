package store

import "fmt"

// configColumn 把驱动交回的 JSON 文本列值（nil / []byte / string）规整成字节。
// UserConfig、ClientConfig、PortConfig 的 Scan 共用它，它们的列都是 text。
func configColumn(value any) ([]byte, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil
	case []byte:
		return v, nil
	case string:
		return []byte(v), nil
	default:
		return nil, fmt.Errorf("store: cannot scan config column of type %T", value)
	}
}
