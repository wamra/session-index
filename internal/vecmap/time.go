package vecmap

import "time"

func timeFromUnix(ts int64) string { return time.Unix(ts, 0).UTC().Format("2006-01-02") }
