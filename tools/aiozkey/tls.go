package main

import (
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig/certgen"
)

func newTLSCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tls",
		Short: "Certificates for aioz-common/tlsconfig: a CA and one certificate per service",
		Long: `Certificates for aioz-common/tlsconfig: a CA, servers, mutual-TLS clients.

A root CA signs service certificates directly, or signs one intermediate CA
that signs them instead. Services trust only the root either way.

For development, tests and small deployments. Production certificates come
from cert-manager or Vault in the same layout, so a service does not care which
one issued its files.

Every certificate is <dir>/<name>.pem (mode 0644) and its key
<dir>/<name>.key.pem (mode 0600). An existing file is never overwritten, and a
run that fails leaves neither file behind.`,
	}
	cmd.AddCommand(
		newTLSCACommand(),
		newTLSIntermediateCommand(),
		newTLSServiceCommand(),
		newTLSServerCommand(),
		newTLSClientCommand(),
		newTLSInspectCommand(),
	)
	return cmd
}

func newTLSCACommand() *cobra.Command {
	var (
		dir, name, commonName, keyType string
		validity                       time.Duration
	)
	cmd := &cobra.Command{
		Use:   "ca",
		Short: "Write a new self-signed root CA",
		Long: `Write a new self-signed root CA.

The root signs service certificates, or one level of intermediate CA (path
length one); an intermediate can sign service certificates only. Its key is the
one file here that must never leave the machine that issues certificates;
services need only <name>.pem.`,
		Example: "  aiozkey tls ca --dir ./tls --name ca",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, issued, err := certgen.NewCA(dir, name, certgen.CAOptions{
				CommonName: commonName,
				KeyType:    certgen.KeyType(keyType),
				Validity:   validity,
			})
			if err != nil {
				return err
			}
			return printIssued(cmd.OutOrStdout(), issued)
		},
	}
	cmd.Flags().
		StringVar(&dir, "dir", "", "directory to write to (created with mode 0700)")
	cmd.Flags().StringVar(&name, "name", "ca", "file name, without extension")
	cmd.Flags().
		StringVar(&commonName, "common-name", "", "subject common name (default: --name)")
	keyTypeFlag(cmd, &keyType)
	cmd.Flags().
		DurationVar(&validity, "validity", certgen.DefaultCAValidity, "how long the CA is valid")
	_ = cmd.MarkFlagRequired("dir")
	return cmd
}

func newTLSIntermediateCommand() *cobra.Command {
	var (
		ca                             caFlags
		dir, name, commonName, keyType string
		validity                       time.Duration
	)
	cmd := &cobra.Command{
		Use:   "intermediate",
		Short: "Issue an intermediate CA from the root, to sign service certificates with",
		Long: `Issue an intermediate CA from the root.

The root key signs it once and goes back into the vault; day-to-day issuing
uses the intermediate (pass it as --ca to service, server and client).
Services keep trusting only the root: a certificate the intermediate issues is
written with the intermediate after it, so <name>.pem carries the chain.

The intermediate can sign service certificates only (path length zero), and
may not outlive the root. A root made before aiozkey gave roots path length
one cannot sign an intermediate.`,
		Example: "  aiozkey tls intermediate --ca ./tls/ca.pem --dir ./tls --name services-ca",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			authority, err := ca.load()
			if err != nil {
				return err
			}
			_, issued, err := authority.IssueIntermediate(
				dir,
				name,
				certgen.IntermediateOptions{
					CommonName: commonName,
					KeyType:    certgen.KeyType(keyType),
					Validity:   validity,
				},
			)
			if err != nil {
				return err
			}
			return printIssued(cmd.OutOrStdout(), issued)
		},
	}
	ca.register(cmd)
	cmd.Flags().
		StringVar(&dir, "dir", "", "directory to write to (created with mode 0700)")
	cmd.Flags().
		StringVar(&name, "name", "", "file name, without extension, e.g. services-ca")
	cmd.Flags().
		StringVar(&commonName, "common-name", "", "subject common name (default: --name)")
	keyTypeFlag(cmd, &keyType)
	cmd.Flags().
		DurationVar(&validity, "validity", certgen.DefaultIntermediateValidity, "how long the intermediate is valid")
	_ = cmd.MarkFlagRequired("dir")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

func newTLSServiceCommand() *cobra.Command {
	var (
		ca                    caFlags
		dir, name, keyType    string
		dnsNames, ipAddresses []string
		validity              time.Duration
	)
	cmd := &cobra.Command{
		Use:   "service",
		Short: "Issue a service's one certificate, for serving and calling over mutual TLS",
		Long: `Issue a service's one certificate, for serving and calling over mutual TLS.

This is the usual command: the same pair goes into the service's gRPC server
(grpcapi tls.cert-file) and its gRPC clients (grpcclient tls.cert-file).

--name is the service's identity, carried as the URI SAN spiffe://aioz/<name>,
which is what a server's allowed-clients lists. It must be a DNS label:
lowercase letters, digits and '-'. --dns and --ip are the names other services
dial to reach it; at least one is required.`,
		Example: "  aiozkey tls service --ca ./tls/ca.pem --dir ./tls --name invoice --dns invoice.internal --ip 10.0.0.7",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			authority, err := ca.load()
			if err != nil {
				return err
			}
			ips, err := parseIPs(ipAddresses)
			if err != nil {
				return err
			}
			issued, err := authority.IssueService(
				dir,
				name,
				certgen.ServiceOptions{
					DNSNames: dnsNames,
					IPs:      ips,
					KeyType:  certgen.KeyType(keyType),
					Validity: validity,
				},
			)
			if err != nil {
				return err
			}
			return printIssued(cmd.OutOrStdout(), issued)
		},
	}
	ca.register(cmd)
	cmd.Flags().
		StringVar(&dir, "dir", "", "directory to write to (created with mode 0700)")
	cmd.Flags().StringVar(&name, "name", "", "service name, e.g. invoice")
	cmd.Flags().
		StringSliceVar(&dnsNames, "dns", nil, "DNS name other services dial")
	cmd.Flags().
		StringSliceVar(&ipAddresses, "ip", nil, "IP address other services dial")
	keyTypeFlag(cmd, &keyType)
	cmd.Flags().
		DurationVar(&validity, "validity", certgen.DefaultLeafValidity, "how long the certificate is valid")
	_ = cmd.MarkFlagRequired("dir")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

func newTLSServerCommand() *cobra.Command {
	var (
		ca                    caFlags
		dir, name, keyType    string
		dnsNames, ipAddresses []string
		validity              time.Duration
	)
	cmd := &cobra.Command{
		Use:   "server",
		Short: "Issue a server-only certificate (most services want \"service\")",
		Long: `Issue a server certificate.

--dns and --ip are the names clients dial; at least one is required, and each
may be repeated or comma-separated. The certificate may not outlive its CA.`,
		Example: "  aiozkey tls server --ca ./tls/ca.pem --dir ./tls --name invoice --dns invoice.internal --ip 10.0.0.7",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			authority, err := ca.load()
			if err != nil {
				return err
			}
			ips, err := parseIPs(ipAddresses)
			if err != nil {
				return err
			}
			issued, err := authority.IssueServer(
				dir,
				name,
				certgen.ServerOptions{
					DNSNames: dnsNames,
					IPs:      ips,
					KeyType:  certgen.KeyType(keyType),
					Validity: validity,
				},
			)
			if err != nil {
				return err
			}
			return printIssued(cmd.OutOrStdout(), issued)
		},
	}
	ca.register(cmd)
	cmd.Flags().
		StringVar(&dir, "dir", "", "directory to write to (created with mode 0700)")
	cmd.Flags().StringVar(&name, "name", "", "file name, without extension")
	cmd.Flags().StringSliceVar(&dnsNames, "dns", nil, "DNS name clients dial")
	cmd.Flags().
		StringSliceVar(&ipAddresses, "ip", nil, "IP address clients dial")
	keyTypeFlag(cmd, &keyType)
	cmd.Flags().
		DurationVar(&validity, "validity", certgen.DefaultLeafValidity, "how long the certificate is valid")
	_ = cmd.MarkFlagRequired("dir")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

func newTLSClientCommand() *cobra.Command {
	var (
		ca                 caFlags
		dir, name, keyType string
		validity           time.Duration
	)
	cmd := &cobra.Command{
		Use:   "client",
		Short: "Issue a client-only certificate, for a process that calls but does not serve",
		Long: `Issue a mutual-TLS client certificate for a service.

--name is the service's identity: the certificate carries it as the URI SAN
spiffe://aioz/<name>, which is what a gRPC server's allowed-clients lists. It
must be a DNS label: lowercase letters, digits and '-'.`,
		Example: "  aiozkey tls client --ca ./tls/ca.pem --dir ./tls --name billing",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			authority, err := ca.load()
			if err != nil {
				return err
			}
			issued, err := authority.IssueClient(
				dir,
				name,
				certgen.ClientOptions{
					KeyType:  certgen.KeyType(keyType),
					Validity: validity,
				},
			)
			if err != nil {
				return err
			}
			return printIssued(cmd.OutOrStdout(), issued)
		},
	}
	ca.register(cmd)
	cmd.Flags().
		StringVar(&dir, "dir", "", "directory to write to (created with mode 0700)")
	cmd.Flags().StringVar(&name, "name", "", "service name, e.g. billing")
	keyTypeFlag(cmd, &keyType)
	cmd.Flags().
		DurationVar(&validity, "validity", certgen.DefaultLeafValidity, "how long the certificate is valid")
	_ = cmd.MarkFlagRequired("dir")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

func newTLSInspectCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "inspect <file>",
		Short:   "Print what a PEM certificate file holds",
		Example: "  aiozkey tls inspect ./tls/billing.pem",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			infos, err := certgen.Inspect(args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			for i, info := range infos {
				if i > 0 {
					if _, err := fmt.Fprintln(out); err != nil {
						return err
					}
				}
				if err := printInfo(out, info); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// caFlags are the two flags that name the issuing CA.
type caFlags struct{ cert, key string }

func (f *caFlags) register(cmd *cobra.Command) {
	cmd.Flags().
		StringVar(&f.cert, "ca", "", "CA certificate, e.g. ./tls/ca.pem")
	cmd.Flags().
		StringVar(&f.key, "ca-key", "", "CA private key (default: --ca with .pem replaced by .key.pem)")
	_ = cmd.MarkFlagRequired("ca")
}

func (f *caFlags) load() (*certgen.CA, error) {
	key := f.key
	if key == "" {
		key = strings.TrimSuffix(f.cert, ".pem") + ".key.pem"
	}
	return certgen.LoadCA(f.cert, key)
}

func keyTypeFlag(cmd *cobra.Command, target *string) {
	cmd.Flags().StringVar(target, "type", string(certgen.KeyTypeECDSA),
		fmt.Sprintf("key type: %s (P-256) or %s (3072 bits)", certgen.KeyTypeECDSA, certgen.KeyTypeRSA),
	)
}

func parseIPs(raw []string) ([]net.IP, error) {
	ips := make([]net.IP, 0, len(raw))
	for _, s := range raw {
		ip := net.ParseIP(s)
		if ip == nil {
			return nil, fmt.Errorf("--ip %q is not an IP address", s)
		}
		ips = append(ips, ip)
	}
	return ips, nil
}

func printIssued(out io.Writer, issued certgen.Issued) error {
	if _, err := fmt.Fprintf(
		out,
		"cert file: %s\nkey file:  %s\n",
		issued.CertPath,
		issued.KeyPath,
	); err != nil {
		return err
	}
	infos, err := certgen.Inspect(issued.CertPath)
	if err != nil {
		return err
	}
	return printInfo(out, infos[0])
}

func printInfo(out io.Writer, info certgen.Info) error {
	var b strings.Builder
	fmt.Fprintf(&b, "subject:   %s\n", info.Subject)
	fmt.Fprintf(&b, "issuer:    %s\n", info.Issuer)
	fmt.Fprintf(&b, "serial:    %s\n", info.Serial)
	fmt.Fprintf(&b, "key:       %s\n", info.KeyType)
	fmt.Fprintf(&b, "ca:        %t\n", info.IsCA)
	fmt.Fprintf(
		&b,
		"valid:     %s to %s\n",
		info.NotBefore.UTC().
			Format(time.RFC3339),
		info.NotAfter.UTC().Format(time.RFC3339),
	)
	if len(info.DNSNames) > 0 {
		fmt.Fprintf(&b, "dns:       %s\n", strings.Join(info.DNSNames, ", "))
	}
	if len(info.IPs) > 0 {
		fmt.Fprintf(&b, "ip:        %s\n", strings.Join(info.IPs, ", "))
	}
	if len(info.URIs) > 0 {
		fmt.Fprintf(&b, "uri:       %s\n", strings.Join(info.URIs, ", "))
	}
	if info.Identity != "" {
		fmt.Fprintf(&b, "identity:  %s\n", info.Identity)
	}
	_, err := io.WriteString(out, b.String())
	return err
}
