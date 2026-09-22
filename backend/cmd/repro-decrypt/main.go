package main

import (
	"fmt"
	"os"

	"github.com/unideploy/unideploy/pkg/crypto"
)

// 解密指定密文并输出明文(诊断用)
func main() {
	if err := crypto.Init(os.Getenv("SECRET_ENCRYPT_KEY")); err != nil {
		fmt.Println("init:", err)
		return
	}
	plain, err := crypto.Decrypt(os.Args[1])
	if err != nil {
		fmt.Println("decrypt:", err)
		return
	}
	fmt.Println(plain)
}
