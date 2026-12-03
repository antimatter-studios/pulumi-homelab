import * as pulumi from "@pulumi/pulumi";
/**
 * A service an account runs itself, from boot and without a login.
 */
export declare class SystemdUserUnit extends pulumi.CustomResource {
    /**
     * Get an existing SystemdUserUnit resource's state with the given name, ID, and optional extra
     * properties used to qualify the lookup.
     *
     * @param name The _unique_ name of the resulting resource.
     * @param id The _unique_ provider ID of the resource to lookup.
     * @param opts Optional settings to control the behavior of the CustomResource.
     */
    static get(name: string, id: pulumi.Input<pulumi.ID>, opts?: pulumi.CustomResourceOptions): SystemdUserUnit;
    /**
     * Returns true if the given object is an instance of SystemdUserUnit.  This is designed to work even
     * when multiple copies of the Pulumi SDK have been loaded into the same process.
     */
    static isInstance(obj: any): obj is SystemdUserUnit;
    readonly createOnly: pulumi.Output<boolean | undefined>;
    readonly enabled: pulumi.Output<boolean>;
    /**
     * Whether the account's systemd runs without a login.
     */
    readonly linger: pulumi.Output<boolean>;
    readonly mode: pulumi.Output<string>;
    readonly name: pulumi.Output<string>;
    /**
     * Where the unit file is, in the account's home.
     */
    readonly path: pulumi.Output<string>;
    readonly started: pulumi.Output<boolean>;
    readonly unit: pulumi.Output<string>;
    /**
     * What systemctl --user show says the unit file state is.
     */
    readonly unitFileState: pulumi.Output<string>;
    readonly user: pulumi.Output<string>;
    /**
     * SHA-256 of the bytes last written by the provider, used to guard deletion.
     */
    readonly writtenDigest: pulumi.Output<string | undefined>;
    /**
     * Create a SystemdUserUnit resource with the given unique name, arguments, and options.
     *
     * @param name The _unique_ name of the resource.
     * @param args The arguments to use to populate this resource's properties.
     * @param opts A bag of options that control this resource's behavior.
     */
    constructor(name: string, args: SystemdUserUnitArgs, opts?: pulumi.CustomResourceOptions);
}
/**
 * The set of arguments for constructing a SystemdUserUnit resource.
 */
export interface SystemdUserUnitArgs {
    /**
     * Preserve an existing entry and leave it in place on deletion. Defaults to false.
     */
    createOnly?: pulumi.Input<boolean>;
    /**
     * Whether it starts at boot. On by default.
     */
    enabled?: pulumi.Input<boolean>;
    /**
     * The unit file's mode, 0644 by default.
     */
    mode?: pulumi.Input<string>;
    /**
     * The unit's name, without .service.
     */
    name: pulumi.Input<string>;
    /**
     * Whether it is running now. On by default.
     */
    started?: pulumi.Input<boolean>;
    /**
     * The unit file's content. A missing final newline is added. User= and Group= do not belong in it.
     */
    unit: pulumi.Input<string>;
    /**
     * The account the service belongs to and runs as.
     */
    user: pulumi.Input<string>;
}
