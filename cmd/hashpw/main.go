// hashpw вычисляет ADMIN_PASSWORD_HASH (pbkdf2-sha256). Пароль читается без эха из tty;
// если stdin не tty — читается строка (для скриптов): printf 'pass\n' | go run ./cmd/hashpw
package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"syscall"

	"github.com/a-elita/a-elita-go/internal/auth"
	"golang.org/x/term"
)

func main() {
	var b []byte
	if term.IsTerminal(int(syscall.Stdin)) {
		fmt.Fprint(os.Stderr, "admin password: ")
		var err error
		if b, err = term.ReadPassword(int(syscall.Stdin)); err != nil {
			fmt.Fprintln(os.Stderr, "read:", err)
			os.Exit(1)
		}
		fmt.Fprintln(os.Stderr)
	} else {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && strings.TrimSpace(line) == "" {
			fmt.Fprintln(os.Stderr, "read:", err)
			os.Exit(1)
		}
		b = []byte(strings.TrimSpace(line))
	}
	if len(b) < 8 {
		fmt.Fprintln(os.Stderr, "password must be at least 8 characters")
		os.Exit(1)
	}
	h, err := auth.HashPassword(string(b))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(h)
}
