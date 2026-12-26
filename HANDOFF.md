# How we work
Short version of the owner's workflow.

1. Scripts check, agents think.
2. One small task at a time, merged and working before the next.
3. One agent, unless tasks are independent and the checks are reliable.
4. Stop when the goal is met.

## Each task
1. Pick: broken main, then lost data or security, then what the first usable version needs.
2. Write it in at most 10 lines: Goal, Done when (1 to 4 provable facts), Look at, Not included, Size (S or M).
3. Show one rough picture before building anything visual.
4. Bugs: failing test first, then the fix.
5. `make check`, look at the diff once, open one pull request of about 300 lines.
6. Review by risk, then merge.

## Done
- [ ] `make check` passes together with current main
- [ ] each "Done when" fact is proven by a test or shown output
- [ ] tried once the way a user would use it
- [ ] docs changed if behaviour changed
- [ ] nothing half-done; anything left out is stated

## Reviews
- Low risk (text, styling, tests): checks and your own look
- Normal (feature, bug fix): one fresh reviewer, once
- High (login, user data, migrations, core logic): one thorough reviewer; a second only if data could be lost or exposed

Block only for wrong results, lost data, a security hole, a crash or a broken main, proven with an input and a wrong result. A second round checks only the fix. After two failed rounds, split the task.

## Tests
Fixed clock, time zone, seeds and data. No network. Never wait a fixed time. A random failure is a bug: fix it before the next feature.

## More agents
Only when tasks touch different files, each has its own "Done when", and `check` is reliable. Start with 2 builders, each in its own worktree. One coordinator merges, one at a time, tested with current main. More than 3 waiting pull requests: start nothing new. Send the 10-line task, not the history; reports are at most 8 lines.

## Tokens
Search, then read only the part needed. Long output goes to a file; show failures. Run independent commands together. Never poll. Script anything done twice. Issues only for lost data, crashes, security or plan needs; the rest goes under "Later" in STATUS.md.

## Stop
When the first usable version is done or everything left needs the owner. End background jobs, update STATUS.md, report what works, what doesn't and what was never tried for real.

## Owner
Ask only about what PLAN.md lists under "Owner decides", together, with a recommendation. Two failed attempts at one idea means stop and try another cause.
