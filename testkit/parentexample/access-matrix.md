# Access matrix

| Action | Owner | Another person | Administrator | Not signed in | Network | Break-glass card |
|---|---|---|---|---|---|---|
| See the requests `request.list` | own | own | yes | no | no | no |
| Open a request, with its comments, notes and attachments `request.read` | own | own | yes | no | no | no |
| Send a request `request.create` | yes | yes | yes | no | no | no |
| Comment on a request `comment.create` | own | own | yes | no | no | no |
| Add an internal note `note.create` | no | no | yes | no | no | no |
