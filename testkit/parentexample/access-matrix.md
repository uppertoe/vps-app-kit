# Access matrix

| Action | Owner | Another person | Administrator | Another tenant | Not signed in | Network | Break-glass card |
|---|---|---|---|---|---|---|---|
| See the requests `request.list` | own | own | yes | no | no | no | no |
| Open a request, with its comments and notes `request.read` | own | own | yes | no | no | no | no |
| Send a request `request.create` | yes | yes | yes | no | no | no | no |
| Comment on a request `comment.create` | own | own | yes | no | no | no | no |
| Add an internal note `note.create` | no | no | yes | no | no | no | no |
