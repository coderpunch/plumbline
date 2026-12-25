import random, json
random.seed(20261225)
v3 = [("AV","NALP"),("AC","LH"),("PR","NLH"),("UI","NR"),("S","UC"),("C","NLH"),("I","NLH"),("A","NLH")]
v3t = [("E","XUPFH"),("RL","XOTWU"),("RC","XURC")]
v3e = [("CR","XLMH"),("MAV","XNALP"),("MC","XNLH")]
v4 = [("AV","NALP"),("AC","LH"),("AT","NP"),("PR","NLH"),("UI","NPA"),("VC","HLN"),("VI","HLN"),("VA","HLN"),("SC","HLN"),("SI","HLN"),("SA","HLN")]
v4t = [("E","XAPU")]
v4e = [("CR","XHML"),("IR","XHML"),("AR","XHML"),("MAV","XNALP"),("MVC","XHLN")]
out=[]
def pick(ms): return [f"{k}:{random.choice(vs)}" for k,vs in ms]
for i in range(120):
    ver = random.choice(["3.0","3.1"])
    parts = pick(v3)
    if i%3==0: parts += pick(v3t)
    if i%5==0: parts += pick(v3e)
    out.append(f"CVSS:{ver}/"+"/".join(parts))
for i in range(120):
    parts = pick(v4)
    if i%3==0: parts += pick(v4t)
    if i%4==0: parts += pick(v4e)
    out.append("CVSS:4.0/"+"/".join(parts))
# fixed cases: all-none, all-high, boundaries
out += [
 "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:N",
 "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H",
 "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:C/C:H/I:H/A:H",
 "CVSS:3.0/AV:N/AC:L/PR:N/UI:N/S:U/C:L/I:N/A:N",
 "CVSS:3.1/AV:P/AC:H/PR:H/UI:R/S:U/C:L/I:N/A:N",
 "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N",
 "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:N/VI:N/VA:N/SC:N/SI:N/SA:N",
 "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N/E:U",
 "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N/E:U/CR:L/IR:L/AR:L",
 "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H/E:U/RL:O/RC:U",
 # malformed
 "CVSS:3.1/AV:N", "garbage", "", "AV:N/AC:L/Au:N/C:P/I:P/A:P",
 "cvss:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H",
 "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H/",
 "CVSS:3.1/AV:X/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H",
 "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H/AV:L",
 "CVSS:2.0/AV:N/AC:L/Au:N/C:P/I:P/A:P",
 "CVSS:4.0/AV:N/AC:L",
 "CVSS:3.1/C:H/I:H/A:H/AV:N/AC:L/PR:N/UI:N/S:U",
 "CVSS:4.0/AC:L/AV:N/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N",
 "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:Z",
 "CVSS:3.0/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H (extra)",
]
print("\n".join(out))
