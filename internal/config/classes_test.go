package config

import "testing"

// TestClassCaps: the load refuses a size class above the caps of the
// admission policy (Spec 9.2 "The admission policy caps each Pod at the l
// values", Spec 5.6.1, Spec 5.8.1): class l for every class, class s also
// for the configuration check Pod (Spec 5.16), and a CPU limit below the
// 1 CPU of the init container prepare.
func TestClassCaps(t *testing.T) {
	cases := []struct {
		name, yaml, path, text string
	}{
		{"l cpu", "l:\n      cpuLimit: \"3\"\n", "limits.classes.l.cpuLimit", "above the admission cap of a job Pod"},
		{"l memory", "l:\n      memory: 9Gi\n      nodeMaxMemoryMiB: 4096\n", "limits.classes.l.memory", "8Gi"},
		{"l ephemeral", "l:\n      ephemeralLimit: 25Gi\n", "limits.classes.l.ephemeralLimit", "24Gi"},
		{"m tmp", "m:\n      tmp: 19Gi\n      ephemeralLimit: 24Gi\n", "limits.classes.m.tmp", "18Gi"},
		{"m containerbase", "m:\n      containerbase: 5Gi\n", "limits.classes.m.containerbase", "4Gi"},
		{"s memory above the check cap", "s:\n      memory: 4Gi\n", "limits.classes.s.memory", "configuration check Pod"},
		{"s cpu above the check cap", "s:\n      cpuLimit: 1500m\n", "limits.classes.s.cpuLimit", "configuration check Pod"},
		{"s ephemeral above the check cap", "s:\n      ephemeralLimit: 9Gi\n", "limits.classes.s.ephemeralLimit", "configuration check Pod"},
		{"cpu limit below the init limit", "m:\n      cpuRequest: 500m\n      cpuLimit: 900m\n", "limits.classes.m.cpuLimit", "init container prepare"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			newFixture(RoleController, minimalYAML+"limits:\n  classes:\n    "+c.yaml).wantProblem(t, c.path, c.text)
		})
	}
	// At the caps: the default classes and a class m equal to class l load.
	ok := "limits:\n  classes:\n    m:\n      cpuLimit: \"2\"\n      memory: 8Gi\n      tmp: 18Gi\n      containerbase: 4Gi\n" +
		"      ephemeralLimit: 24Gi\n      nodeMaxMemoryMiB: 4096\n"
	newFixture(RoleController, minimalYAML+ok).mustLoad(t)
	newFixture(RoleController, minimalYAML).mustLoad(t)
	for name, cl := range DefaultClasses() {
		for _, q := range []struct{ v, cap Quantity }{
			{cl.Memory, JobClassCap.Memory}, {cl.EphemeralLimit, JobClassCap.EphemeralLimit},
			{cl.Tmp, JobClassCap.Tmp}, {cl.Containerbase, JobClassCap.Containerbase},
		} {
			if q.v.Bytes() > q.cap.Bytes() {
				t.Errorf("default class %s %s above the cap %s", name, q.v, q.cap)
			}
		}
	}
	if l := DefaultClasses()["l"]; l.CPULimit != JobClassCap.CPULimit || l.Memory != JobClassCap.Memory ||
		l.EphemeralLimit != JobClassCap.EphemeralLimit || l.Tmp != JobClassCap.Tmp || l.Containerbase != JobClassCap.Containerbase {
		t.Errorf("JobClassCap %+v differs from the class l of Spec 5.6.1 %+v", JobClassCap, l)
	}
}
