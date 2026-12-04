package tower

import "strings"

// Within is true when p is dir or lies below it, on a "/" boundary: a path in a directory or a
// dataset under another (nvme/vms/puck is not within nvme/vms/pu). dir is taken as given, so a
// caller trims its trailing slash first.
func Within(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
