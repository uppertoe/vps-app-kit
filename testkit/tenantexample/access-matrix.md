# Access matrix

| Action | Owner | Another person | Administrator | Another tenant | Not signed in | Network | Break-glass card |
|---|---|---|---|---|---|---|---|
| See the requests `request.list` | own | own | yes | no | no | no | no |
| Open a request `request.read` | own | own | yes | no | no | no | no |
| Close a request `request.close` | own | own | yes | no | no | no | no |
| Add a request `request.add` | yes | yes | yes | no | no | no | no |
| See the resources `resource.list` | yes | yes | yes | no | no | no | no |
| Rename a resource `resource.rename` | no | no | yes | no | no | no | no |
| See the notes `note.list` | own or flagged | own or flagged | own or flagged | no | no | no | no |
| Open a note `note.read` | own or flagged | own or flagged | own or flagged | no | no | no | no |
