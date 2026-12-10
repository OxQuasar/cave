- Our goal is to move fast on this and get an mvp. Keep reviews and test cases to a minimum for critical areas only. 
- Minor Bugs are ok, we'll fix later. Just get the structure right and no critical bugs
- By default, after implementation changes pass their critical checks, commit and push to the working branch and redeploy the Cave app in ssh cave@cave:~/cave. Verify the running app and preview. After committing, `scripts/deploy.sh` does the push, redeploy and verification. (When user requests otherwise, follow request)

## Design brief: Linux for communities

- Cave should feel like a community tool, not a startup landing page. Favor clarity, direct copy, and obvious links over sales language or oversized calls to action.
- Take cues from Unix manual pages and community-run websites: compact monospace typography, simple rules, a dark canvas, and a restrained green accent. No fake terminals, blinking cursors, scanlines, or glow.

## Build reusable capabilities

- Build features and APIs for reuse across pages and communities. Don't hardcode a feature to its first page or use case. For example, ordinary posts should not require project-specific fields; add those fields only where they matter.
- Let pages control layout, styling, and how users interact with Cave features. Keep permissions, validation, and writes to shared data in Cave. Built-in chat and paired agents should be able to use the same page APIs.
- Start with the smallest reusable design. Leave room for new uses without building a framework for hypothetical ones.
