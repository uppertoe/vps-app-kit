# Access matrix

| Action | Owner | Another person | Administrator | Not signed in | Network | Break-glass card |
|---|---|---|---|---|---|---|
| See the requests `request.list` | own | own | yes | no | no | no |
| Open a request, with its comments and notes `request.read` | own | own | yes | no | no | no |
| Send a request `request.create` | yes | yes | yes | no | no | no |
| Confirm that a resolved request is resolved `request.confirm` | own | own | own | no | no | no |
| Comment on a request `comment.create` | own | own | yes | no | no | no |
| Delete a comment `comment.delete` | own | own | yes | no | no | no |
| Add an internal note `note.create` | no | no | yes | no | no | no |

Only the person who sent a request confirms its resolution, so an
administrator confirms only their own requests. The row runs on resolved
requests; the app's own tests check that an open request cannot be
confirmed.
