# Used by scripts/merge.sh. Reads a file with diff3 conflict markers and
# resolves every conflict where the base side is empty (both sides only added
# lines): main's lines ("theirs", after =======) first, then the branch's.
# Exits 1, printing nothing useful, if any conflict changed existing lines.
/^<<<<<<< / && !inc { inc = 1; part = "ours"; ours = ""; base = ""; theirs = ""; basen = 0; next }
inc && /^\|\|\|\|\|\|\| / { part = "base"; next }
inc && /^=======$/ { part = "theirs"; next }
inc && /^>>>>>>> / {
	inc = 0
	if (basen > 0) bad = 1
	out = out theirs ours
	next
}
inc {
	if (part == "ours") ours = ours $0 "\n"
	else if (part == "base") { base = base $0 "\n"; basen++ }
	else theirs = theirs $0 "\n"
	next
}
{ out = out $0 "\n" }
END {
	if (bad || inc) exit 1
	printf "%s", out
}
