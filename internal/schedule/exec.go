package schedule

import "os/exec"

// ExecRunner runs the real command.
type ExecRunner struct{}

func (ExecRunner) Run(name string, args ...string) (string, error) {
	b, err := exec.Command(name, args...).CombinedOutput()
	return string(b), err
}
