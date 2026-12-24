package dock

import _ "embed"

// fetchScript 在遊戲的容器裡跑，下載的事不讓有特權的程式碰。
//
//go:embed fetch.sh
var fetchScript string
