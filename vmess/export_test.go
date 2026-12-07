package vmess

// export_test.go 存放只给测试用的参考实现：生产代码不带解码/哈希包装。

import (
	"crypto/aes"
	"hash"
	"hash/fnv"
	"time"
)

// decodeAuthID 解密并校验 AuthID：返回内嵌时间戳。每次调用重做 KDF 派生与
// AES key schedule，认证热路径走 Validator.Match（块已预计算），这里只供测试对照。
func decodeAuthID(cmdKey []byte, id authID) (time.Time, error) {
	block, err := aes.NewCipher(KDF16(cmdKey, KDFSaltConstAuthIDEncryptionKey))
	if err != nil {
		return time.Time{}, err
	}
	var plain authID
	block.Decrypt(plain[:], id[:])
	at, ok := authPlainTime((*[16]byte)(&plain), time.Now())
	if !ok {
		return time.Time{}, errAuthIDInvalidTime
	}
	return at, nil
}

// fnvNew32a 返回请求头校验用的 32 位 FNV-1a 哈希。
func fnvNew32a() hash.Hash32 { return fnv.New32a() }

// IsMux 判断该请求是否是 mux 主连接：命令为 Mux，或目标为标记域名 v1.mux.cool。
func (r *Request) IsMux() bool {
	return r.Command == RequestCommandMux || r.Target.Host == MuxCoolHost
}
