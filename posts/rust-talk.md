---
title: My OWASP talk on Rust's adoption in the Linux kernel
date: 2026-12-11
tags: [linux, rust, coding, security]
---

<img src="./static/images/rust-talk.jpeg" alt="My talk" class="blog_img">

Back in mid September, I gave an hour long talk to my local OWASP (now called the Open Worldwide Application Security Project) chapter about why Rust was being adopted as the first major language addition to the Linux kernel since its creation. I was significantly delayed in writing a post about it because of two reasons. Firstly, I had to figure out how to add images to these posts, which was a minor challenge (posts are markdown files which are parsed into HTML trees). Secondly, I was spending most of my free time working on my relational database project, which I have just recently finished. I'll write a post on the development process for that in a bit. My intention for this post is to summarize the contents of that talk for posterity.

I gave this talk in reaction to the wave of CVEs discovered in the Linux kernel earlier this year, particularly the Copy Fail (CVE-2026-31431) exploit which was discovered in April. This exploit allowed an unprivileged user to gain root privileges through the execution of a single python script. I'll go into further details about how this exploit works later. This exploit was significant not because of what it was capable of, but instead because of its longevity. This exploit had first been introduced into the kernel in 2017, meaning it had remained undetected for nearly a decade before being discovered. It was only recently discovered because of a static code security analysis performed by AI. Its discovery, alongside the surge of other CVEs discovered (over 11,000 in 2026 at the time of writing, compared to only 5,683 in 2025), suggested a new reality for application security where exploits in open source code may be identified and exploited before even the developers themselves are aware of its presence. 

These exploits remained hidden for so long because they relied on subtle programming errors which are difficult to identify, even when reviewed by experienced systems programmers. They use errors like use after free, faulty pointer type-casting, and other logical errors to write information to privileged locations using unprivileged processes. The subset of humans who could identify them is small: it's restricted to those who can program in idiomatic C, intimately understand kernel internals, and have actively reviewed the code where the exploit is introduced. Given those restrictions, it can be easy to miss something for almost a decade.

Copy-Fail is actually a fantastic example of how difficult these exploits are to identify. As I mentioned, the exploit can be carried out using a single python script only slightly over 700 bytes large. However, this script is intentionally golfed and essentially unreadable in this form. For the purposes of the talk, I refactored the script into a more readable form. This version eliminated the payload bytes and kernel int values for formatting purposes.

```python
def send_payload(file, payload_pos, payload_bytes):
    sock = socket.socket(AF_ALG, SOCK_SEQPACKET, 0)
    sock.bind(("aead", "authencesn(hmac(sha256),cbc(aes))"))
    sock.setsockopt(SOL_ALG, ALG_SET_KEY, bytes.fromhex('0800010000000010' + '0'*64))
    sock.setsockopt(SOL_ALG, ALG_SET_AEAD_AUTHSIZE, None, 4)

    op_sock, _ = sock.accept()
    offset = payload_pos + 4
    op_sock.sendmsg(
        [b"A"*4 + payload_bytes], 
        [
            (SOL_ALG, ALG_SET_OP, NULL * 4),
            (SOL_ALG, ALG_SET_IV, b'\x10' + NULL * 19),
            (SOL_ALG, ALG_SET_AEAD_ASSOCLEN, b'\x08' + NULL * 3)
        ],
        MSG_MORE
    )

    read, write = os.pipe()
    os.splice(file, write, offset, offset_src = 0)
    os.splice(read, op_sock.fileno(), offset)

    try:
        op_sock.recv(8 + payload_pos)
    except:
        0

file = os.open("/usr/bin/su", READ_ONLY)
i = 0
while i < len (payload):
    send_payload(file, i, payload[i:i+4])
    i += 4
    
os.system("su")
```

The function ```send_payload``` does the work of the exploit, and it can be divided into three parts. The first part creates a new socket of the ```AF_ALG``` which is used for giving userspace programs access to the cryptographic functions of the kernel, allowing an unprivileged program to perform encryptions. It is bound to a specific algorithm called authencesn, which stands for Authenticated Encryption with Extended Sequence Numbers. The implementation of this algorithm is where the logic bug is found. The second part of the function sets up the message to be sent into this socket, consisting of the payload bytes and a few options, notably a defined ```ASSOCLEN``` value describing the length of the output buffer. The third part does the most important operation, setting up a splice between the algorithm socket and an arbitrary file. The ```splice()``` syscall passes pages by reference to whatever is on the output end of the splice, allowing the read end to write directly to the write end instead of copying data between userspace and kernelspace. This design is intentional: such operations are extremely costly (O(n) for copying vs O(1) for write by reference). This function is then called in a loop over the payload bytes, sending 4 payload bytes into the socket per call, with the target of the splice being the ```su``` binary, which is finally called to grant the user root access, the permissions to do so having been written directly into the binary.

The exploit relies on the authencesn algorithm's usage of an internal kernel structure called a scatterlist, defined as follows:

```c
struct scatterlist {
    unsigned long   page_link;
    unsigned int    offset;
    unsigned int    length;
    dma_addr_t      dma_address;
};
```

The struct describes a single node in a linked list, where ```page_link``` is the pointer to the next node (kinda, it does other things too). The remaining three values describe a section of physical memory, identified by the dma address of that memory, the offset from that address, and the length of bytes described. When chained together, a scatterlist can describe multiple non-contiguous sections of memory as one virtual block of memory, making it extremely useful and extremely dangerous. Importantly, scatterlists serve as the functional input into the splice(), as a scatterlist is used to represent the file as it exists in memory. This means that a scatterlist essentially serves a mutable reference to a portion of memory.

It is important to note that all AEAD algorithms use their input scatterlist as their output scatterlist. Normally AEAD algorithms first write data to an output buffer before writing that data back to the scatterlist to ensure that no overflow occurs. This way, data is only ever read from the input, and it is effectively replaced when the output gets written to the list. However, this is only a convention, and the authencesn algorithm breaks this convention by using its scatterlist as a working space for authentication tags, the last bytes of the input scatterlist. Instead of being written into the buffer, these tag bytes are chained onto the end of the output scatterlist. Because these are chained and not copied, they still reference whatever pages the input scatterlist referenced. So a read-only input scatterlist has some of its nodes chained onto a writable output scatterlist, allowing whatever those nodes referenced to now be altered. 

The script sets up a read-only scatterlist for the ```su``` binary by splicing it into the algorithm socket. The output scatterlist is formed using parts of the input scatterlist. Then authencesn uses that output scatterlist to do a byte rearrangement required by HMAC (I don't know why, I'll find out later), and this is the critical mistake. The byte rearrangement writes to that output scatterlist, which contains some of the input file, specifically at the end of the buffer, where the tag should be located. If you define the authentication tag as being a few bytes shorter, then a write to that scatterlist would overwrite where the previous authentication tags were (this being the spliced file). So the script can write bytes directly into the target file. The payload then becomes simple: it's a set of assembly instructions which sets the UID of the current user to 0, which effectively gives the user root level access upon the execution of ```su```.

As you can see, this exploit is extremely complex, requiring detailed knowledge of multiple different Linux systems and coding structures. I was only able to make sense of the exploit after reading several writeups about the exploit and refactoring the script myself. This kind of bug is even more difficult to consider when you're already doing the hard work of writing performant code for the most widely used open-source operating system in the world. This is the primary reason why Rust is being adopted.

Rust was first approved for experimental usage in the Linux kernel in 2023, and was adopted as an official language a little over a year ago. It's a systems programming language, meaning it's designed to be used in programs which care about raw performance, zero overhead or runtime costs, and memory safety. However, unlike its predecessor languages (C and C++), Rust utilizes multiple modern language concepts which guarantee safety that those languages cannot.

Chief among these features is the concept of the borrow checker and aliasing xor mutability. All variables are declared as immutable by default in Rust, meaning they cannot be modified after being declared. This may seem like a hindrance, but working in Rust demonstrates that most of the variables you use only exist to be referenced, with only a small set of important variables needing to be modified. Variables being immutable by default helps clearly define the boundaries of state within your program. Secondly, to avoid the problem of the underlying value of a pointer being changed from underneath the pointer, the Rust compiler enforces a rule called aliasing xor mutability. This means that, for any variable that can be referenced, that variable can have either multiple immutable references or a single mutable reference, but never both. This rule ensures that a variable can only ever be changed in one place in the program. It also guarantees that if a variable is being read or referenced in multiple places, its value won't change. These two concepts can, in theory, eliminate the kinds of bugs presented by the Copy-Fail exploit. If a scatterlist is formulated as a sequence of immutable references, then it would be impossible to accidentally write code which can write back to the input file. 

Rust doesn't just help with these errors. Rust introduces Error and Option types to represent errors and optionals, streamlining how errors can be handled within a program and allowing programmers to alter recovery behavior accordingly. The Option type allows programmers to represent a possible Null type while also forcing them to handle the potential Null data invariant. Match statements are similar to switch statements in other languages, but Rust forces the programmer to handle every potential variant of the object undergoing pattern matching. It also introduces explicit and implicit lifetimes to guarantee that an object exists for as long as it is in use, preventing a whole class of use after free errors. The ethos of the language is clear: make all possible states explicit and ensure that each potential state is handled explicitly through syntax itself. 

The strict rules compiler may seem harsh, but it is a massive boon to systems programmers. The compiler will force them to consider edge cases and memory usage without having to reason about it themselves, allowing them to dedicate more attention to the core logic of the code rather than memory management and safety paradigms. One can see why such a language would be appealing to a project like the Linux kernel. It eliminates a whole class of potential security issues that would normally be major considerations for the programmer. And in large projects where there are lots of implicit rules and conventions, a strict system for how errors are handled and memory is managed reduces inconsistencies between code and guarantees safety across subsystems written by different programmers from different decades.

This isn't to say that Rust will replace C. C is still extremely necessary, especially when considering the core firmware of the kernel which must be unsafe by default. In order to perform these tasks, Rust must also resort to using raw pointers in ```unsafe``` blocks, effectively eliminating the above security benefits. However, Rust can be used to reduce the exposed surface area of the kernel. Instead of an entire codebase relying on these unsafe conventions, the kernel can be formulated as a thin, tightly designed and controlled interface for unsafe operations, which exposes safe types and data for a Rust layer to use more broadly. 

My biggest hope is that I'll be able to contribute some Rust to the kernel one day, but I have a lot more learning before that will happen. Anyways, thank you for reading my first serious post on my blog. If you see any inaccuracies, please reach out: I'd much rather be corrected than falsely believe myself to be correct. See ya around!
