- **PosixAcl: an import by id writes the state a create of the imported inputs writes** (#161).
  The imported inputs now also declare the path's owner and group by name (one getfacl can only
  give as a number is left out), and the state owns the entries it lists, with one `actual` entry
  each, instead of owning none and recording every entry on the path. `exact` is left at its
  default, which removes nothing, because getfacl cannot say it. States imported before this keep
  refreshing and diffing exactly as they did. After a new import, a program that declares fewer
  named entries than the path has removes the others on its next update, as it would after a
  create of the imported inputs.
