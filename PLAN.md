# Hacker House MVP plan

## Goal

Help Hacker House attendees find projects that need their skills and post or update their own projects during the event.

## Scope

| Surface | MVP behavior |
| --- | --- |
| Home | Public landing page linking to Hacker House. Start with no announcements; add them when needed. |
| Hacker House | A pre-created, publicly readable shared page for the hackathon. Signed-in participants can post a project with a title, short description, what help they still need, and a contact link. Make it clear that posts and contact links are public. |
| Personal page | Create one automatically on a user's first email sign-in. Only the owner can view and edit it in the MVP. |
| AI chat | Give each signed-in user a private chat. Start with one DeepSeek model through OpenRouter, funded by the organizers. Enforce per-user limits and a total event budget on the server. Chat cannot publish posts or modify pages. |

## Page types and permissions

There are two user page types: **personal** (one owner) and **shared** (an admin group). Event and community pages use the same shared page type. Home is a site landing page, not another user page type.

- **Project posts publish immediately.** The author can edit their own post without approval; event admins can hide it. A project post is not a shared-page edit.
- **Shared-page edits require approval.** Signed-in participants can submit proposed changes to shared content, such as the description, rules, or announcements. The published page changes only when a page admin approves the proposal. Rejected proposals leave the published page unchanged. This is an in-app workflow, not a Git workflow.
- Pre-create Hacker House and assign its admins during setup. Defer self-serve creation of community pages and management of their admin groups until after the first event.

## Build order

1. Set up a Go backend, Svelte frontend, and PostgreSQL. Add email magic-link sign-in, automatic personal-page creation, the public home, and the pre-created Hacker House page.
2. Add project listing, immediate publishing, author edits, and admin moderation. Verify the event's main loop end to end before adding the remaining features.
3. Add the shared-page proposal and approval workflow.
4. Add private AI chat with server-side spending controls. Select the model and set the credit limits before enabling it for the event.

## Acceptance checks

- A visitor can reach Hacker House and browse projects without signing in.
- A first-time user can sign in by email and gets exactly one personal page; other users cannot view or edit it.
- A signed-in participant can publish and update a project immediately. Another participant cannot edit it, and an admin can hide it from the public listing.
- A shared-page proposal does not affect the published page before approval, and a non-admin cannot approve it.
- Users cannot read each other's chats. Chat requests stop when the user's allowance or the event budget is exhausted.
