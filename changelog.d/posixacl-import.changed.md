- **PosixAcl: an import writes the state a create of the imported inputs writes** (#161), and its
  id now says which entries it owns. Pulumi reads an import by id alone, with no inputs, for both
  `pulumi import` and the `import` resource option, so:
  - `/mnt/pool` owns no entries, and the update after the import only adds. Before, the inputs
    listed every named entry while the state owned none.
  - `/mnt/pool#*` owns every named access entry and every default entry but the mask, for
    `pulumi import`'s generated code. **The next update removes any of these the program does
    not declare**, as it would after a create of the imported inputs, so on a shared path import
    with the full declaration or by the bare path.
  - `/mnt/pool#user:svc,default:user:svc` owns exactly the listed entries.

  The imported inputs also declare the owner and group by name (a numeric one is left out), and
  `exact` stays at its default, because getfacl cannot say it. States imported before this keep
  refreshing and diffing exactly as they did.
